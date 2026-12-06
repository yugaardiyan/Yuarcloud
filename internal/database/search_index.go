package database

// Full-text search over file names.
//
// Search used to be `name LIKE '%q%'`. A leading wildcard cannot be served from
// a B-tree index, so SQLite scanned every row the caller could reach — the whole
// files table for an unrestricted admin, the whole home for a scoped user. FTS5's
// trigram tokenizer indexes the three-byte runs a LIKE pattern must contain, so
// the same query is answered from an index instead.
//
// FTS5 is not part of the default mattn/go-sqlite3 build; it needs the
// `sqlite_fts5` build tag, which the Makefile and the Dockerfile pass. A binary
// built without it is not broken: the index is simply left off and the search
// handler falls back to LIKE. This file owns both halves of that contract.
//
// The index is an FTS5 *external content* table: it stores only the trigram
// index and reads the names back from files. Triggers keep it in step, so every
// path that writes a name — create, copy, rename, adopt — is covered without the
// call sites having to know the index exists.

import (
	"log"

	"gorm.io/gorm"
)

const (
	searchIndexName = "files_search"
	searchMarkerKey = "migration.fts_trigram.v1"
)

// SetupSearchIndex creates the trigram index over files.name and the triggers
// that keep it synchronised, and backfills it once. It reports whether the index
// is present and usable. Safe to call on every boot.
//
// When FTS5 is not compiled in, the triggers are dropped. They name a table that
// cannot exist without the module, and a trigger that cannot run would fail every
// insert into files — not just a search. With no triggers the index is simply
// absent, and callers fall back to LIKE.
func SetupSearchIndex(db *gorm.DB) bool {
	if db.Dialector.Name() != "sqlite" {
		return false
	}

	if err := db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS ` + searchIndexName +
		` USING fts5(name, content='files', content_rowid='rowid', tokenize='trigram')`).Error; err != nil {
		// Almost always "no such module: fts5" on a build without the tag.
		dropSearchTriggers(db)
		return false
	}

	// The create above can report success on an existing table even when this
	// build has no FTS5 module, so prove the table is actually queryable before
	// trusting it.
	var probe int
	if err := db.Raw(`SELECT count(*) FROM ` + searchIndexName).Scan(&probe).Error; err != nil {
		dropSearchTriggers(db)
		return false
	}

	for _, ddl := range []string{
		`CREATE TRIGGER IF NOT EXISTS ` + searchIndexName + `_ai AFTER INSERT ON files BEGIN
			INSERT INTO ` + searchIndexName + `(rowid, name) VALUES (new.rowid, new.name);
		END`,
		`CREATE TRIGGER IF NOT EXISTS ` + searchIndexName + `_ad AFTER DELETE ON files BEGIN
			INSERT INTO ` + searchIndexName + `(` + searchIndexName + `, rowid, name) VALUES ('delete', old.rowid, old.name);
		END`,
		// Only a name change disturbs the index. A path rewrite (rename, move,
		// trash, restore) leaves name alone, so `UPDATE OF name` keeps the common
		// bulk updates from doing needless index work.
		`CREATE TRIGGER IF NOT EXISTS ` + searchIndexName + `_au AFTER UPDATE OF name ON files BEGIN
			INSERT INTO ` + searchIndexName + `(` + searchIndexName + `, rowid, name) VALUES ('delete', old.rowid, old.name);
			INSERT INTO ` + searchIndexName + `(rowid, name) VALUES (new.rowid, new.name);
		END`,
	} {
		if err := db.Exec(ddl).Error; err != nil {
			// A trigger that cannot be created leaves the table half-wired; the
			// table is harmless on its own, but the index would silently drift.
			// Remove what exists and report search unavailable.
			log.Printf("Note: full-text search triggers not created: %v", err)
			dropSearchTriggers(db)
			return false
		}
	}

	// Backfill once. The marker makes the initial build a one-time cost: an
	// existing library pays it a single time, and afterwards only the triggers
	// touch the index.
	var done int64
	if err := db.Raw("SELECT count(*) FROM settings WHERE key = ?", searchMarkerKey).Scan(&done).Error; err != nil {
		// No settings table means a partially-migrated database; leave search on
		// the LIKE fallback rather than build against a schema that is not there.
		return false
	}
	if done == 0 {
		if err := db.Exec(`INSERT INTO ` + searchIndexName + `(` + searchIndexName + `) VALUES('rebuild')`).Error; err != nil {
			log.Printf("Note: full-text search index not built: %v", err)
			return false
		}
		if err := db.Exec(
			"INSERT OR REPLACE INTO settings (key, value, description, created_at, updated_at) VALUES (?, ?, ?, datetime('now'), datetime('now'))",
			searchMarkerKey, "built", "Trigram full-text index over files.name",
		).Error; err != nil {
			return false
		}
	}

	return true
}

// SearchIndexEnabled reports whether SetupSearchIndex has left a usable index on
// this database. The handler reads it once and picks FTS or LIKE.
func SearchIndexEnabled(db *gorm.DB) bool {
	if db.Dialector.Name() != "sqlite" {
		return false
	}
	var n int64
	if err := db.Raw("SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = ?", searchIndexName+"_ai").
		Scan(&n).Error; err != nil {
		return false
	}
	return n > 0
}

// SearchSubquery returns a query selecting the rowids of the files rows whose
// name matches the LIKE pattern, served from the trigram index. The pattern must
// already be escaped for LIKE; the caller owns that so the escaping lives in one
// place next to the fallback that shares it.
func SearchSubquery(db *gorm.DB, pattern string) *gorm.DB {
	return db.Table(searchIndexName).Select("rowid").Where("name LIKE ? ESCAPE '\\'", pattern)
}

func dropSearchTriggers(db *gorm.DB) {
	for _, name := range []string{searchIndexName + "_ai", searchIndexName + "_ad", searchIndexName + "_au"} {
		db.Exec("DROP TRIGGER IF EXISTS " + name)
	}
}
