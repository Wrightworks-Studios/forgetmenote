package decision

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"forgetmenote/internal/pg"

	"github.com/jackc/pgx/v5"
)

// RedactNotebook gives fn every record that belongs to notebook, as a
// notebook purge cleans what quoted the purged content outside it: a record
// that names the notebook as a project or notebook anywhere in its body, such
// as its jobs, settings and citation checks, and the plans and results of its
// jobs. fn returns the record's new body and whether it changed. With write, each
// changed record is written back under its lock, after fn runs again on the
// body the lock found; otherwise nothing changes. A job's plan and results are
// written only under the job's lock, so they are redacted in the job's
// transaction, read there whether or not they existed when the records were
// listed. It returns how many records fn changed. A record fn refuses is left
// as it was; the others are still redacted, and the error says how many were
// refused. No record's content is returned or logged.
func (j *Records) RedactNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), write bool) (int, error) {
	return j.redactNotebook(ctx, notebook, fn, nil, write)
}

// PurgeNotebook is RedactNotebook writing. In the transaction that redacts a
// job of the notebook, under the job's lock, finish sees each of the job's
// records, the job's own and the plan and results it owns, as it was and as
// fn left it, and returns the body to write: one that ends the job's work, so
// a writer that read the job before can tell under the job's lock that it
// must not write, or one whose checksum covers what fn left.
func (j *Records) PurgeNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), finish func(name string, before, after []byte) ([]byte, error)) (int, error) {
	if finish == nil {
		return 0, ErrStorage
	}
	return j.redactNotebook(ctx, notebook, fn, finish, true)
}

func (j *Records) redactNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), finish func(string, []byte, []byte) ([]byte, error), write bool) (int, error) {
	if notebook == "" || fn == nil {
		return 0, ErrStorage
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// A notebook's purge fence names the notebook but holds none of its
	// content, so it is neither redacted nor counted.
	rows, err := j.db.Pool.Query(ctx, `SELECT name FROM jev_records WHERE org = $1 AND NOT starts_with(name, 'purges/')
		AND jsonb_path_exists(body, '$.** ? (@.project == $p || @.notebook == $p)', jsonb_build_object('p', $2::text))
		ORDER BY name`, j.db.Org, notebook)
	if err != nil {
		return 0, ErrStorage
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, ErrStorage
	}
	changed, skipped := 0, 0
	var refusal error
	for _, name := range names {
		if !recordName(name) {
			continue
		}
		// A job's plan and results name the job, not the notebook. Its plan is
		// written when the job is created, or when a version-2 job, which holds
		// its plan itself, first changes, and its results as its runs finish
		// their work, each in a transaction holding the job's lock.
		id, job := strings.CutPrefix(name, "jobs/")
		group := func(ctx context.Context, q pg.Querier) ([]Body, error) {
			rows, err := q.Query(ctx, `SELECT name, body::text FROM jev_records WHERE org = $1 AND (name = $2 OR name = $3 OR name ^@ $4) ORDER BY name`, j.db.Org, name, "plans/"+id, "results/"+strings.TrimSuffix(id, ".json")+"-")
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Body, error) {
				var body Body
				return body, row.Scan(&body.Name, &body.raw)
			})
		}
		if !job {
			group = func(ctx context.Context, q pg.Querier) ([]Body, error) {
				raw, err := j.read(ctx, q, name)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil, nil
				}
				return []Body{{Name: name, raw: raw}}, err
			}
		}
		if !write {
			members, err := group(ctx, j.db.Pool)
			if err != nil {
				return changed, ErrStorage
			}
			for _, member := range members {
				if _, redacted, err := fn(member.raw); err != nil {
					skipped, refusal = skipped+1, err
				} else if redacted {
					changed++
				}
			}
			continue
		}
		if !job {
			// Lock only a record that holds the content.
			members, err := group(ctx, j.db.Pool)
			if err != nil {
				return changed, ErrStorage
			}
			if len(members) == 0 {
				continue
			}
			_, redacted, err := fn(members[0].raw)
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
			members, err := group(ctx, tx)
			if err != nil {
				return err
			}
			for _, member := range members {
				raw := member.raw
				next, redacted, err := fn(raw)
				if err != nil {
					refused = append(refused, err)
					next, redacted = raw, false
				}
				if job && finish != nil {
					// A job fn refused still stops.
					finished, finishErr := finish(member.Name, raw, next)
					if finishErr != nil {
						if err == nil {
							refused = append(refused, finishErr)
						}
						continue
					}
					next = finished
				}
				if bytes.Equal(next, raw) {
					continue
				}
				if err = j.put(ctx, tx, member.Name, next); err != nil {
					return err
				}
				if redacted {
					written++
				}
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
