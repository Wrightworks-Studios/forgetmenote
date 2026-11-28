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
	"github.com/jackc/pgx/v5/pgconn"
)

// RedactNotebook gives fn every record that belongs to notebook, as a
// notebook purge cleans what quoted the purged content outside it: a record
// that names the notebook as a project or notebook anywhere in its body, such
// as its jobs, settings and citation checks, and the plans and results of its
// jobs. fn returns the record's new body and whether it changed. Without
// write nothing changes, and it counts what fn would change. With write, each
// changed record is written back under its lock, after fn runs again on the
// body the lock found. A job's plan and results are written only under the
// job's lock: the job and its plan are redacted in one transaction under it,
// then its results, read then whether or not they existed when the records
// were listed, in batches of redactBatch, each a transaction under it too.
//
// A record it cannot redact, because fn refuses it or its transaction
// fails, is deleted instead, as deleting needs none of what it quoted: a job
// with its plan and results, as its runner could still write while the job
// is not finished. One it can neither redact nor delete, or does not reach
// because ctx ended or redactFailures deletions in a row failed, it returns,
// a job by its own name, for a later DeleteUnredacted. It returns how many
// records fn changed; its error says how many it deleted and left. No
// record's content is returned or logged.
func (j *Records) RedactNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), write bool) (int, error) {
	changed, _, err := j.redactNotebook(ctx, notebook, fn, nil, write)
	return changed, err
}

// PurgeNotebook is RedactNotebook writing, returning the records it left.
// In the transactions that redact a job of the notebook, under the job's
// lock, finish sees each of the job's records, the job's own and the plan and
// results it owns, as it was and as fn left it, and returns the body to
// write: one that ends the job's work, so a writer that read the job before
// can tell under the job's lock that it must not write, or one whose
// checksum covers what fn left.
func (j *Records) PurgeNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), finish func(name string, before, after []byte) ([]byte, error)) (int, []string, error) {
	if finish == nil {
		return 0, nil, ErrStorage
	}
	return j.redactNotebook(ctx, notebook, fn, finish, true)
}

// DeleteUnredacted deletes, without reading them, the records PurgeNotebook
// left, each under its lock, a job with its plan and results, and returns
// those it could not delete.
func (j *Records) DeleteUnredacted(ctx context.Context, left []string) []string {
	var still []string
	for _, name := range left {
		if !recordName(name) {
			continue
		}
		if _, err := j.deleteUnit(ctx, name); err != nil {
			still = append(still, name)
		}
	}
	return still
}

// deleteUnit deletes the record name under its lock, a job with its plan and
// results, and returns how many records it deleted.
func (j *Records) deleteUnit(ctx context.Context, name string) (int, error) {
	var deleted int64
	err := j.lockedIn(ctx, name, func(ctx context.Context, tx pgx.Tx) error {
		id, job := strings.CutPrefix(name, "jobs/")
		var tag pgconn.CommandTag
		var err error
		if job {
			tag, err = tx.Exec(ctx, `DELETE FROM jev_records WHERE org = $1 AND (name = $2 OR name = $3 OR name ^@ $4)`, j.db.Org, name, "plans/"+id, "results/"+strings.TrimSuffix(id, ".json")+"-")
		} else {
			tag, err = tx.Exec(ctx, `DELETE FROM jev_records WHERE org = $1 AND name = $2`, j.db.Org, name)
		}
		deleted = tag.RowsAffected()
		return err
	})
	return int(deleted), err
}

func (j *Records) redactNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), finish func(string, []byte, []byte) ([]byte, error), write bool) (int, []string, error) {
	if notebook == "" || fn == nil {
		return 0, nil, ErrStorage
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	// A notebook's purge fence names the notebook but holds none of its
	// content, so it is neither redacted nor counted.
	rows, err := j.db.Pool.Query(ctx, `SELECT name FROM jev_records WHERE org = $1 AND NOT starts_with(name, 'purges/')
		AND jsonb_path_exists(body, '$.** ? (@.project == $p || @.notebook == $p)', jsonb_build_object('p', $2::text))
		ORDER BY name`, j.db.Org, notebook)
	if err != nil {
		return 0, nil, ErrStorage
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, nil, ErrStorage
	}
	if !write {
		return j.countNotebook(ctx, names, fn)
	}
	changed, deleted, failures := 0, 0, 0
	var left []string
	var cause error
	for i, name := range names {
		if ctx.Err() != nil || failures >= redactFailures {
			left = append(left, names[i:]...)
			break
		}
		if !recordName(name) {
			continue
		}
		written, err := j.redactUnit(ctx, name, fn, finish)
		changed += written
		if err == nil {
			failures = 0
			continue
		}
		cause = err
		// What it could not redact it deletes: deleting reads none of it.
		n, err := j.deleteUnit(ctx, name)
		if err != nil {
			failures++
			left = append(left, name)
			continue
		}
		failures = 0
		deleted += n
	}
	var errs []error
	if deleted > 0 {
		errs = append(errs, fmt.Errorf("%d judgment records could not be redacted and were deleted", deleted))
	}
	if len(left) > 0 {
		errs = append(errs, fmt.Errorf("%d judgment records could not be redacted and are deleted later, unread", len(left)))
	}
	if len(errs) > 0 {
		return changed, left, errors.Join(append(errs, cause)...)
	}
	return changed, nil, nil
}

// errRefused is what a record fn refuses, or finish, makes of its unit.
var errRefused = errors.New("a judgment record cannot be redacted")

// redactUnit redacts the record name, a job with its plan and results, and
// returns how many records fn changed, or an error when it could not redact
// them all: one fn or finish refused, or a transaction that failed.
func (j *Records) redactUnit(ctx context.Context, name string, fn func([]byte) ([]byte, bool, error), finish func(string, []byte, []byte) ([]byte, error)) (int, error) {
	id, job := strings.CutPrefix(name, "jobs/")
	if !job {
		// Lock only a record that holds the content.
		found, err := one(j, name)(ctx, j.db.Pool, "")
		if err != nil {
			return 0, ErrStorage
		}
		if len(found) == 0 {
			return 0, nil
		}
		_, redacted, err := fn(found[0].raw)
		if err != nil {
			return 0, errors.Join(errRefused, err)
		}
		if !redacted {
			return 0, nil
		}
		written, refused, _, _, err := j.redactMembers(ctx, name, one(j, name), "", fn, nil, true)
		if err == nil && len(refused) > 0 {
			err = errors.Join(errRefused, refused[0])
		}
		return written, err
	}
	// A job's plan and results name the job, not the notebook. Its plan is
	// written when the job is created, or when a version-2 job, which holds
	// its plan itself, first changes, and its results as its runs finish
	// their work, each in a transaction holding the job's lock. The job and
	// its plan are redacted, and finished, first: a writer that read the job
	// before is refused after that, so the results it wrote before are all
	// there to redact, in batches, each under the job's lock.
	changed, refused, _, _, err := j.redactMembers(ctx, name, jobAndPlan(j, name, "plans/"+id), "", fn, finish, true)
	if err == nil && len(refused) > 0 {
		err = errors.Join(errRefused, refused[0])
	}
	if err != nil {
		return changed, err
	}
	results := resultsOf(j, "results/"+strings.TrimSuffix(id, ".json")+"-")
	for after := ""; ; {
		if ctx.Err() != nil {
			return changed, ctx.Err()
		}
		written, refused, read, last, err := j.redactMembers(ctx, name, results, after, fn, finish, true)
		changed += written
		if err == nil && len(refused) > 0 {
			err = errors.Join(errRefused, refused[0])
		}
		if err != nil {
			return changed, err
		}
		if read < redactBatch || last == "" {
			return changed, nil
		}
		after = last
	}
}

// countNotebook counts, reading without a lock, what fn would change of
// names and their jobs' plans and results.
func (j *Records) countNotebook(ctx context.Context, names []string, fn func([]byte) ([]byte, bool, error)) (int, []string, error) {
	changed, refusedCount, unread := 0, 0, false
	var refusal error
	for _, name := range names {
		if ctx.Err() != nil {
			unread = true
			break
		}
		if !recordName(name) {
			continue
		}
		id, job := strings.CutPrefix(name, "jobs/")
		finds := []members{one(j, name)}
		if job {
			finds = []members{jobAndPlan(j, name, "plans/"+id), resultsOf(j, "results/"+strings.TrimSuffix(id, ".json")+"-")}
		}
		for k, find := range finds {
			for after := ""; ; {
				written, refused, read, last, err := j.redactMembers(ctx, name, find, after, fn, nil, false)
				changed += written
				refusedCount += len(refused)
				if len(refused) > 0 {
					refusal = refused[0]
				}
				if err != nil {
					unread = true
				}
				if err != nil || k == 0 || read < redactBatch || last == "" {
					break
				}
				after = last
			}
		}
	}
	var errs []error
	if refusedCount > 0 {
		errs = append(errs, fmt.Errorf("%d judgment records cannot be redacted and are deleted instead", refusedCount), refusal)
	}
	if unread {
		errs = append(errs, errors.New("some judgment records could not be read"))
	}
	return changed, nil, errors.Join(errs...)
}

// redactBatch is how many results of a job one transaction redacts, and
// redactFailures how many failed deletions in a row stop a redaction.
var redactBatch = 64

const redactFailures = 3

// members reads, through q, the records one transaction redacts, the next
// ones after a name where they come in batches.
type members func(ctx context.Context, q pg.Querier, after string) ([]Body, error)

func one(j *Records, name string) members {
	return func(ctx context.Context, q pg.Querier, _ string) ([]Body, error) {
		raw, err := j.read(ctx, q, name)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return []Body{{Name: name, raw: raw}}, err
	}
}

func jobAndPlan(j *Records, name, plan string) members {
	return func(ctx context.Context, q pg.Querier, _ string) ([]Body, error) {
		return j.bodies(ctx, q, `SELECT name, body::text FROM jev_records WHERE org = $1 AND (name = $2 OR name = $3) ORDER BY name`, j.db.Org, name, plan)
	}
}

func resultsOf(j *Records, prefix string) members {
	return func(ctx context.Context, q pg.Querier, after string) ([]Body, error) {
		return j.bodies(ctx, q, `SELECT name, body::text FROM jev_records WHERE org = $1 AND name ^@ $2 AND name > $3 ORDER BY name LIMIT $4`, j.db.Org, prefix, after, redactBatch)
	}
}

func (j *Records) bodies(ctx context.Context, q pg.Querier, query string, args ...any) ([]Body, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Body, error) {
		var body Body
		return body, row.Scan(&body.Name, &body.raw)
	})
}

// redactMembers gives fn, and finish when set, the records find reads after
// after, in one transaction holding name's lock when write is set, writing
// what they change, or only counting without write. It returns how many fn
// redacted, the refusals, how many it read and the last name read.
func (j *Records) redactMembers(ctx context.Context, name string, find members, after string, fn func([]byte) ([]byte, bool, error), finish func(string, []byte, []byte) ([]byte, error), write bool) (written int, refused []error, read int, last string, err error) {
	redact := func(ctx context.Context, q pg.Querier, put func(name string, raw []byte) error) error {
		written, refused, read, last = 0, nil, 0, ""
		found, err := find(ctx, q, after)
		if err != nil {
			return err
		}
		read = len(found)
		if read > 0 {
			last = found[read-1].Name
		}
		for _, member := range found {
			raw := member.raw
			next, redacted, err := fn(raw)
			if err != nil {
				refused = append(refused, err)
				next, redacted = raw, false
			}
			if finish != nil {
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
			if put != nil {
				if err = put(member.Name, next); err != nil {
					return err
				}
			}
			if redacted {
				written++
			}
		}
		return nil
	}
	if !write {
		if err = redact(ctx, j.db.Pool, nil); err != nil {
			written, refused, err = 0, nil, ErrStorage
		}
		return
	}
	err = j.lockedIn(ctx, name, func(ctx context.Context, tx pgx.Tx) error {
		return redact(ctx, tx, func(name string, raw []byte) error { return j.put(ctx, tx, name, raw) })
	})
	if err != nil {
		// Nothing it decided was committed.
		written, refused = 0, nil
	}
	return
}
