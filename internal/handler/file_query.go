package handler

import (
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/yuarcloud/yuarcloud/internal/model"
)

// Query fragments shared by more than one file: LIKE escaping, subtree
// matching, and the parent-directory helper.
//
// Separate because whereSubtree is called from CRUD, quota, rename and trash,
// and a helper that four files reach for does not belong inside any one of them.

// escapeLike neutralises LIKE metacharacters so user input matches literally.
func escapeLike(s string) string {
	return strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(s)
}

// subtreeBounds returns the half-open, case-sensitive bounds of everything
// strictly *below* root.
//
// The upper bound is root + "0" rather than root + "\xff": '/' (0x2F) is the
// byte immediately before '0' (0x30), so every path with the prefix root+"/"
// sorts into [root+"/", root+"0") and nothing else does. It is the same bound
// the scope package uses to confine a user to a home.
//
// This replaces the leading-wildcard LIKE the subtree queries used to carry.
// `path LIKE 'root/%'` cannot be served from the path index — SQLite falls back
// to scanning the whole table — and it folds ASCII case, so it can also match a
// sibling whose name differs only by case. A range comparison uses the index and
// compares bytes exactly, which is the case-sensitivity the rest of the app
// already assumes (see scope.ScopeRange).
func subtreeBounds(root string) (string, string) {
	return root + "/", root + "0"
}

// subtreeMatch builds the WHERE fragment and arguments matching `root` itself
// plus everything below it, in one call.
//
// Both arms are required. `path = ?` catches the folder row itself; the range
// catches its contents. Either alone is a different bug: the equality without
// the range leaves descendants behind, and the range without the equality drops
// the folder out of its own subtree operations.
//
// It is a byte range and not the `column = ? OR column LIKE ?` it used to be,
// because that LIKE could not use the path index and folded ASCII case. The root
// itself is still included: right for "delete this subtree" and "relabel this
// subtree", wrong for "what is inside this" — so descendantsOf excludes it
// rather than inheriting the choice from here.
//
// It is written this way rather than letting callers write the fragment inline
// because `q.Where(subtreeMatch(...))` expands a two-value call into the
// variadic args as a single slice, binding it to the first placeholder and
// leaving the rest unbound — a query that still compiles and matches nothing.
func subtreeMatch(column, root string) (string, []interface{}) {
	lower, upper := subtreeBounds(root)
	return fmt.Sprintf("(%s = ? OR (%s >= ? AND %s < ?))", column, column, column),
		[]interface{}{root, lower, upper}
}

// whereDescendants applies the same bounds as whereSubtree without the root row.
//
// Order is deepest-first, so a caller rewriting paths can process a child before
// its parent without either order mattering for correctness.
func (h *FileHandler) whereDescendants(root string) *gorm.DB {
	if root == "" {
		return h.db
	}
	lower, upper := subtreeBounds(root)
	return h.db.Where("path >= ? AND path < ?", lower, upper).
		Order("LENGTH(path) DESC")
}

// whereSubtree applies subtreeMatch to a query.
//
// This exists as its own function rather than letting callers write
// `q.Where(subtreeMatch(...))`: Go expands a two-value call into two
// arguments, so the slice lands in the variadic `args ...interface{}` as a
// single element and gets bound to the first placeholder, leaving the second
// unbound. The query still compiles and matches nothing — the same silent
// failure this whole change is about.
func whereSubtree(q *gorm.DB, column, root string) *gorm.DB {
	clause, args := subtreeMatch(column, root)
	return q.Where(clause, args...)
}

func parentDir(p string) string {
	d := path.Dir(p)
	if d == "." || d == "/" {
		return ""
	}
	return d
}

// subtreePathExpr builds the SQL that swaps a row's root prefix for newRoot:
//
//	newRoot || substr(path, len(root) + 1)
//
// It is deliberately not Go-side surgery per row: one UPDATE can apply it to a
// whole subtree, which is what turns a rename or move from a statement per
// descendant into a single statement.
//
// substr is character-indexed on both SQLite and Postgres, so the offset is
// counted in runes rather than bytes — a root whose name holds a multi-byte
// character would otherwise be split mid-character and produce a path that no
// longer matches the bytes on disk.
func subtreePathExpr(root, newRoot string) clause.Expr {
	return gorm.Expr("? || substr(path, ?)", newRoot, utf8.RuneCountInString(root)+1)
}

// rewriteDescendantPaths swaps the prefix of every row strictly below root for
// newRoot in one UPDATE. Strictly below: the root row is the caller's to update
// (its name as well as its path), so this must not touch it.
//
// The bounds are a byte range, not `path LIKE 'root/%'`, so the UPDATE walks the
// path index instead of scanning the table. A root containing `_`, `%` or `\` is
// compared literally with no ESCAPE clause to get wrong.
func rewriteDescendantPaths(q *gorm.DB, root, newRoot string) *gorm.DB {
	lower, upper := subtreeBounds(root)
	return q.Model(&model.File{}).
		Where("path >= ? AND path < ?", lower, upper).
		Update("path", subtreePathExpr(root, newRoot))
}
