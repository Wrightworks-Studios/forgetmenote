package decision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// RedactNotebook gives fn every record that belongs to notebook, as a
// notebook purge cleans what quoted the purged content outside it: a record
// that names the notebook as a project or notebook anywhere in its body, such
// as its jobs, settings and citation checks, and the plans and results of its
// jobs. fn returns the record's new body and whether it changed. With write, each
// changed record is written back under its lock, after fn runs again on the
// body the lock found; a job's plan is written only under the job's lock, so
// it is redacted in the job's transaction. Otherwise nothing changes. It
// returns how many records fn changed. A record fn refuses is left as it was;
// the others are still redacted, and the error says how many were refused. No
// record's content is returned or logged.
func (j *Records) RedactNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), write bool) (int, error) {
	if notebook == "" || fn == nil {
		return 0, ErrStorage
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	rows, err := j.db.Pool.Query(ctx, `SELECT name FROM jev_records WHERE org = $1
		AND jsonb_path_exists(body, '$.** ? (@.project == $p || @.notebook == $p)', jsonb_build_object('p', $2::text))
		ORDER BY name`, j.db.Org, notebook)
	if err != nil {
		return 0, ErrStorage
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, ErrStorage
	}
	// A job's results name the job, not the notebook; its plan is read with it.
	var prefixes []string
	for _, name := range names {
		if id, ok := strings.CutPrefix(name, "jobs/"); ok {
			prefixes = append(prefixes, "results/"+strings.TrimSuffix(id, ".json")+"-")
		}
	}
	if len(prefixes) > 0 {
		rows, err := j.db.Pool.Query(ctx, `SELECT name FROM jev_records WHERE org = $1 AND name ^@ ANY($2::text[]) ORDER BY name`, j.db.Org, prefixes)
		if err != nil {
			return 0, ErrStorage
		}
		results, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, ErrStorage
		}
		names = append(names, results...)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	changed, skipped := 0, 0
	var refusal error
	for _, name := range names {
		if !recordName(name) {
			continue
		}
		// A job's plan is written when the job is created, or when a version-2
		// job, which holds its plan itself, first changes, in a transaction
		// holding the job's lock. Redacting it in a transaction holding that
		// lock too, whether or not it existed when the records were listed,
		// redacts it whichever runs first.
		group := []string{name}
		if id, ok := strings.CutPrefix(name, "jobs/"); ok {
			group = append(group, "plans/"+id)
		}
		if !write {
			for _, member := range group {
				raw, err := j.read(ctx, j.db.Pool, member)
				if errors.Is(err, pgx.ErrNoRows) {
					continue
				}
				if err != nil {
					return changed, ErrStorage
				}
				if _, redacted, err := fn(raw); err != nil {
					skipped, refusal = skipped+1, err
				} else if redacted {
					changed++
				}
			}
			continue
		}
		if len(group) == 1 {
			// Lock only a record that holds the content.
			raw, err := j.read(ctx, j.db.Pool, name)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return changed, ErrStorage
			}
			_, redacted, err := fn(raw)
			if err != nil {
				skipped, refusal = skipped+1, err
				continue
			}
			if !redacted {
				continue
			}
		}
		written, refused := 0, []error{}
		err = j.locked(name, func(ctx context.Context, tx pgx.Tx) error {
			written, refused = 0, refused[:0]
			for _, member := range group {
				raw, err := j.read(ctx, tx, member)
				if errors.Is(err, pgx.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				next, redacted, err := fn(raw)
				if err != nil {
					refused = append(refused, err)
					continue
				}
				if !redacted || bytes.Equal(next, raw) {
					continue
				}
				if err = j.put(ctx, tx, member, next); err != nil {
					return err
				}
				written++
			}
			return nil
		})
		if err != nil {
			return changed, err
		}
		changed += written
		for _, err := range refused {
			skipped, refusal = skipped+1, err
		}
	}
	if skipped > 0 {
		return changed, errors.Join(fmt.Errorf("%d judgment records cannot be redacted and are left as they are", skipped), refusal)
	}
	return changed, nil
}
