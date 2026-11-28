package filestate

import (
	"context"
	"strings"

	"forgetmenote/internal/pg"

	"github.com/jackc/pgx/v5"
)

// Held reports, for each row of table that scratch holds, whether db's org
// holds a row with the same key and the same values in columns: scratch is
// an org into which an import of a data directory just wrote, in q's
// transaction, which the caller rolls back, so a row held is a record that
// the database still has exactly as those files have it. A row the database
// lacks, or changed since, is not held. The result is keyed by the key
// columns' text joined by "/". Table and column names are the caller's
// constants.
func Held(ctx context.Context, q pg.Querier, table string, db, scratch *pg.DB, key, columns []string) (map[string]bool, error) {
	name := pgx.Identifier{table}.Sanitize()
	var keyText, match []string
	for _, k := range key {
		column := pgx.Identifier{k}.Sanitize()
		keyText = append(keyText, "s."+column+"::text")
		match = append(match, "l."+column+" = s."+column)
	}
	for _, c := range columns {
		column := pgx.Identifier{c}.Sanitize()
		match = append(match, "l."+column+" IS NOT DISTINCT FROM s."+column)
	}
	rows, err := q.Query(ctx, `SELECT `+strings.Join(keyText, ` || '/' || `)+`, EXISTS (SELECT FROM `+name+` l WHERE l.org = $1 AND `+
		strings.Join(match, " AND ")+`) FROM `+name+` s WHERE s.org = $2`, db.Org, scratch.Org)
	if err != nil {
		return nil, err
	}
	held := map[string]bool{}
	var id string
	var same bool
	_, err = pgx.ForEachRow(rows, []any{&id, &same}, func() error {
		held[id] = same
		return nil
	})
	return held, err
}

// AllHeld reports whether every row of held whose key starts with prefix is
// held; "" covers them all.
func AllHeld(held map[string]bool, prefix string) bool {
	for id, same := range held {
		if strings.HasPrefix(id, prefix) && !same {
			return false
		}
	}
	return true
}
