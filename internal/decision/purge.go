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
// jobs. fn returns the record's new body and whether it changed. With write,
// each changed record is written back under its lock, after fn runs again on
// the body the lock found; otherwise nothing changes. A job's plan and results
// are written only under the job's lock: the job and its plan are redacted in
// one transaction under it, then its results, read then whether or not they
// existed when the records were listed, in batches of redactBatch, each a
// transaction under it too. When the job's own transaction fails, its results
// are not redacted either, as the job's runners could still write them. It
// returns how many records fn changed. A record fn refuses is left as it was,
// as is one whose transaction fails, the others are still redacted, and
// after redactFailures failed transactions in a row, or once ctx ends, it
// stops, leaving the records it did not reach as they are. Such records keep
// what they quoted; the error says how many of each there are. No record's
// content is returned or logged.
func (j *Records) RedactNotebook(ctx context.Context, notebook string, fn func([]byte) ([]byte, bool, error), write bool) (int, error) {
	return j.redactNotebook(ctx, notebook, fn, nil, write)
}

// PurgeNotebook is RedactNotebook writing. In the transactions that redact a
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
	changed, skipped, failed, unreached := 0, 0, 0, 0
	var refusal, cause error
	consecutive := 0
	// tally counts one transaction's outcome, covering covered records, and
	// reports whether to go on.
	tally := func(written int, refused []error, covered int, err error) bool {
		changed += written
		for _, err := range refused {
			skipped, refusal = skipped+1, err
		}
		if err == nil {
			consecutive = 0
			return true
		}
		failed, cause = failed+covered, err
		consecutive++
		return consecutive < redactFailures
	}
	// stopped are the names it did not reach, which it counts with their
	// jobs' plans and results at the end.
	var stopped []string
	for i, name := range names {
		if ctx.Err() != nil || consecutive >= redactFailures {
			stopped = names[i:]
			break
		}
		if !recordName(name) {
			continue
		}
		id, job := strings.CutPrefix(name, "jobs/")
		if !job {
			// Lock only a record that holds the content.
			members := one(j, name)
			if write {
				found, err := members(ctx, j.db.Pool, "")
				if err != nil {
					tally(0, nil, 1, ErrStorage)
					continue
				}
				if len(found) == 0 {
					continue
				}
				_, redacted, err := fn(found[0].raw)
				if err != nil {
					skipped, refusal = skipped+1, err
					continue
				}
				if !redacted {
					continue
				}
			}
			written, refused, _, _, err := j.redactMembers(ctx, name, members, "", fn, nil, write)
			tally(written, refused, 1, err)
			continue
		}
		// A job's plan and results name the job, not the notebook. Its plan is
		// written when the job is created, or when a version-2 job, which holds
		// its plan itself, first changes, and its results as its runs finish
		// their work, each in a transaction holding the job's lock. The job and
		// its plan are redacted, and finished, first: a writer that read the
		// job before is refused after that, so the results it wrote before are
		// all there to redact, in batches, each under the job's lock. When that
		// first transaction fails the job is not finished, and its results,
		// which its runner could still write, are not redacted either.
		prefix := "results/" + strings.TrimSuffix(id, ".json") + "-"
		written, refused, read, _, err := j.redactMembers(ctx, name, jobAndPlan(j, name, "plans/"+id), "", fn, finish, write)
		tally(written, refused, max(read, 1), err)
		if err != nil {
			unreached += j.countAfter(prefix, "")
			continue
		}
		results := resultsOf(j, prefix)
		for after := ""; ; {
			if ctx.Err() != nil || consecutive >= redactFailures {
				// The rest of this job's results it did not reach.
				unreached += j.countAfter(prefix, after)
				break
			}
			written, refused, read, last, err := j.redactMembers(ctx, name, results, after, fn, finish, write)
			tally(written, refused, read, err)
			if err != nil && read == 0 {
				// It read nothing: try the same batch again, within the
				// failures in a row it allows.
				continue
			}
			if read < redactBatch || last == "" {
				break
			}
			after = last
		}
	}
	if len(stopped) > 0 {
		unreached += j.countUnits(stopped)
	}
	var errs []error
	if skipped > 0 {
		errs = append(errs, fmt.Errorf("%d judgment records cannot be redacted and are left as they are", skipped), refusal)
	}
	if failed > 0 {
		if write {
			errs = append(errs, fmt.Errorf("%d judgment records could not be redacted and may still quote the content", failed), cause)
		} else {
			errs = append(errs, errors.New("some judgment records could not be read"))
		}
	}
	if unreached > 0 {
		what := "may still quote the content"
		if !write {
			what = "are not counted"
		}
		errs = append(errs, fmt.Errorf("%d judgment records were not checked and %s", unreached, what))
	}
	if len(errs) > 0 {
		return changed, errors.Join(errs...)
	}
	return changed, nil
}

// countAfter counts the records whose names start with prefix and come after
// after, as a stopped redaction reports those it did not reach; one it cannot
// count is no more than none.
func (j *Records) countAfter(prefix, after string) int {
	ctx, cancel := recordContext()
	defer cancel()
	var n int
	if err := j.db.Pool.QueryRow(ctx, `SELECT count(*) FROM jev_records WHERE org = $1 AND name ^@ $2 AND name > $3`, j.db.Org, prefix, after).Scan(&n); err != nil {
		return 0
	}
	return n
}

// countUnits counts names and, for each job among them, its plan and
// results, or len(names) when it cannot count them.
func (j *Records) countUnits(names []string) int {
	var exact, prefixes []string
	for _, name := range names {
		exact = append(exact, name)
		if id, ok := strings.CutPrefix(name, "jobs/"); ok {
			exact = append(exact, "plans/"+id)
			prefixes = append(prefixes, "results/"+strings.TrimSuffix(id, ".json")+"-")
		}
	}
	ctx, cancel := recordContext()
	defer cancel()
	var n int
	if err := j.db.Pool.QueryRow(ctx, `SELECT count(*) FROM jev_records WHERE org = $1 AND (name = ANY($2::text[]) OR name ^@ ANY($3::text[]))`, j.db.Org, exact, prefixes).Scan(&n); err != nil {
		return len(names)
	}
	return n
}

// redactBatch is how many results of a job one transaction redacts, and
// redactFailures how many failed transactions in a row stop a redaction.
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
