package judgments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"forgetmenote/internal/auth"
	"forgetmenote/internal/chat"
	"forgetmenote/internal/decision"
	"forgetmenote/internal/workspace"
	"github.com/Wrightworks-Studios/forgetmenote-core/decide"
	"os"
	"strings"
)

// A purge of a notebook redacts the notebook's judgment records while work
// that read them, or the notes, before the purge may still run on any
// gateway. Two durable fences keep such work from writing the erased content
// back.
//
// Each job records, as its Fence, the purge it was last redacted by. The
// purge sets it in the transaction that redacts the job and its plan under
// the job's lock, the first of the job's transactions, and stops the job
// there (stopJudgmentJobForPurge); its results follow in batches, each under
// the job's lock too. Every write of a job, its plan or its results by work
// that holds the job as it read it (a run's checkpoints and results, a
// reconciled organization action) runs under that lock and is refused when
// the stored fence is no longer the one it read: before the purge it is
// redacted with the job, after it it is refused. Every other change of a job
// reads the job inside its transaction. A record the purge cannot redact is
// left as it is and keeps what it quoted, as the receipt says.
//
// A job not yet stored when the purge lists the notebook's records is held
// off by the notebook's own fence, purges/{digest}.json: preparing a job reads
// it before the notes, and storing the job holds it shared and refuses a job
// prepared before a purge that has written it since. The purge writes it
// before it lists the records, so a job stored first is listed, and one
// stored after was prepared from the notebook as the purge left it.

// errJudgmentJobPurged refuses a write by work that read its job before a
// purge of the notebook stopped it; a runner takes it as a cancellation.
var errJudgmentJobPurged = fmt.Errorf("%w: a purge of the notebook stopped the job", context.Canceled)

// The messages of a job a purge stopped: one a person started, which the
// purge pauses; one that was paused already, whose message, which may say
// how to recover it, the note follows; an automatic one whose notes the purge
// left, which it queues to run again by itself; and an automatic one whose
// notes it changed, which it fails.
const (
	judgmentPurgeMessage  = "A purge of the notebook stopped this run. Continue resumes it while its sources are as they were; otherwise start a new one for the notebook as it is now."
	judgmentPurgeNote     = "A purge of the notebook ran since; Continue resumes this run only while its sources are as they were."
	judgmentPurgeRequeued = "A purge of the notebook interrupted this automatic run; it continues by itself from the notebook as the purge left it."
	judgmentPurgeChanged  = "A purge of the notebook changed the notes this automatic run read; the next automatic check starts a new run from the notebook as the purge left it."
)

func purgeFenceName(project string) string { return "purges/" + auth.Digest(project) + ".json" }

// judgmentPurgeFence is a notebook's purge fence: the latest purge that
// redacted the notebook's judgment records.
type judgmentPurgeFence struct {
	Version  int    `json:"version"`
	Notebook string `json:"notebook"`
	Fence    string `json:"fence"`
}

// purgeFence reads a notebook's purge fence: empty before its first purge.
func (j *judgmentState) purgeFence(project string) (string, error) {
	var fence judgmentPurgeFence
	err := j.read(purgeFenceName(project), &fence)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || fence.Version != 1 || fence.Notebook != project {
		return "", decision.ErrStorage
	}
	return fence.Fence, nil
}

// heldPurgeFence is purgeFence inside tx, holding the fence until tx ends.
func heldPurgeFence(tx decision.Tx, project string) (string, error) {
	var fence judgmentPurgeFence
	err := tx.ReadHeld(purgeFenceName(project), &fence)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || fence.Version != 1 || fence.Notebook != project {
		return "", decision.ErrStorage
	}
	return fence.Fence, nil
}

// purgeJudgmentRecords is the step of a purge that redacts notebook's
// judgment records with redact. It moves the notebook's fence on, reads the
// notebook once for its live automatic jobs (purgeSourcesOf), then redacts
// each job, its plan and its results, setting the job's fence and stopping it
// (purgeStop), and the notebook's other records; a redacted result's
// checksum is computed again, when it held before, so the job still
// discloses it.
func (s *Service) purgeJudgmentRecords(ctx context.Context, notebook string, redact func([]byte) ([]byte, bool, error)) (int, error) {
	fence := auth.Token()
	if err := s.judgmentState.write(purgeFenceName(notebook), judgmentPurgeFence{Version: 1, Notebook: notebook, Fence: fence}); err != nil {
		return 0, err
	}
	return s.judgmentState.records.PurgeNotebook(ctx, notebook, redact, purgeStop(fence, s.purgeSourcesOf(ctx, notebook)))
}

// purgeSources is what a purge read of a live automatic job before it holds
// the job: whether the notes the job reads are as the purge left them, and
// what decides those notes then, which the job must still have: the job it
// is (created when, over which inventory) and the organization actions it
// applied. A checkpoint changes none of them.
type purgeSources struct {
	left      bool
	createdAt string
	inventory string
	advances  int
}

// sourcesOf is what decides the notes job reads.
func sourcesOf(job judgmentJob, left bool) purgeSources {
	return purgeSources{left: left, createdAt: job.CreatedAt, inventory: job.Inventory, advances: len(job.Advances)}
}

// purgeSourcesOf reads, before the purge holds any of them, whether the notes
// each queued or running automatic job of notebook reads are as the purge
// left them: one listing of the notebook's automatic jobs in each of those
// states, then one snapshot of the notebook for each owner, compared with
// each live job's notes. A job it cannot read, a record that is no job or one
// past what a listing returns included, is left out, so the purge fails that
// job rather than run it on what it did not check.
func (s *Service) purgeSourcesOf(ctx context.Context, notebook string) map[string]purgeSources {
	sources := map[string]purgeSources{}
	var listed []judgmentJob
	// Queued first: a job its runner starts between the two is listed.
	for _, state := range []string{"queued", "running"} {
		jobs, _, _, err := s.judgmentState.scanJobs(map[string]any{"project": notebook, "automatic": true, "cancelled": false, "state": state})
		if err == nil {
			listed = append(listed, jobs...)
		}
	}
	type read struct {
		store    *workspace.Store
		snapshot workspace.Snapshot
		err      error
	}
	reads := map[string]read{}
	for _, header := range listed {
		job, err := s.judgmentState.readJob(header.ID)
		if err != nil {
			continue
		}
		r, ok := reads[job.Owner]
		if !ok {
			r.store, r.err = s.catalog.Access(job.Owner, job.Project, "read")
			if r.err == nil {
				r.snapshot, r.err = r.store.SnapshotScoped(ctx, "", judgmentActiveScope())
			}
			reads[job.Owner] = r
		}
		if r.err != nil {
			continue
		}
		sources[job.ID] = sourcesOf(job, sourcesLeftIn(ctx, r.store, r.snapshot, job))
	}
	return sources
}

// afterPurgeFailures creates the automatic job of op, or, when a purge
// failed the job op names, which nothing would start again for the same
// notes, a job of op made distinct by that purge's fence, which no running
// job of op shares.
func afterPurgeFailures(op string, create func(op string) (judgmentJob, error)) (judgmentJob, error) {
	job, err := create(op)
	for range 3 {
		if err != nil || job.State != "failed" || job.Message != judgmentPurgeChanged || job.Fence == "" {
			break
		}
		job, err = create(op + "-" + job.Fence)
	}
	return job, err
}

// sourcesLeftIn reports whether the notes job reads are as snapshot has
// them: a review's pinned sources, or every note an organization run reads,
// with the changes its own actions made.
func sourcesLeftIn(ctx context.Context, store *workspace.Store, snapshot workspace.Snapshot, job judgmentJob) bool {
	if job.Organization == nil {
		return validateJudgmentSourcesIn(ctx, store, job, snapshot) == nil
	}
	current := map[string]string{}
	for _, file := range snapshot.Files {
		current[file.Path] = file.Hash
	}
	for _, note := range job.Notes {
		if current[note.Path] != note.Hash {
			return false
		}
	}
	return true
}

// purgeStop is what the purge with fence does to each of a job's records in
// the job's transactions, from sources, what it read before, and the records
// alone: it reads nothing else while it holds the job. It sets a job's fence
// and stops it, a live automatic one by what sources say of it, failing one
// sources do not have as it is now, and recomputes the checksum of a result
// the redaction changed.
func purgeStop(fence string, sources map[string]purgeSources) func(name string, before, after []byte) ([]byte, error) {
	return func(name string, before, after []byte) ([]byte, error) {
		switch {
		case strings.HasPrefix(name, "jobs/"):
			var job judgmentJob
			if !decide.DecodeStrict(after, &job) {
				return nil, decision.ErrStorage
			}
			if job.Fence == fence {
				// Prepared from the notebook as this purge leaves it.
				return after, nil
			}
			job.Fence = fence
			read, ok := sources[job.ID]
			left := ok && read.left && read == sourcesOf(job, true)
			stopJudgmentJobForPurge(&job, left)
			return json.Marshal(job)
		case strings.HasPrefix(name, "results/") && !bytes.Equal(before, after):
			var was, record judgmentResultRecord
			if !decide.DecodeStrict(before, &was) || was.Hash != resultHash(was.Result) || !decide.DecodeStrict(after, &record) {
				return after, nil
			}
			record.Hash = resultHash(record.Result)
			return json.Marshal(record)
		}
		return after, nil
	}
}

// stopJudgmentJobForPurge ends the work of a job a purge redacted, whose
// runner, on any gateway, held it as it was. A job a person started pauses
// for Continue. An automatic one is queued to run again by itself, with a
// new attempt for the work its runner was doing, since nothing automatic
// resumes a paused job, when the notes it read are as they were; otherwise
// it fails, as a run of it could only pause, and the notebook's next
// automatic check starts a new one. A paused job stays paused, keeping its
// message.
func stopJudgmentJobForPurge(job *judgmentJob, sourcesLeft bool) {
	if job.Cancelled || job.State != "queued" && job.State != "running" && job.State != "paused" {
		return
	}
	job.UpdatedAt = chat.Now()
	switch {
	case job.State == "paused":
		if !strings.Contains(job.Message, judgmentPurgeNote) && !strings.Contains(job.Message, judgmentPurgeMessage) {
			job.Message = strings.TrimSpace(job.Message + " " + judgmentPurgeNote)
		}
	case job.Automatic && !sourcesLeft:
		job.State, job.Message = "failed", judgmentPurgeChanged
	case job.Automatic:
		job.State, job.Message = "queued", judgmentPurgeRequeued
		if job.Current != nil {
			retryWork(job.Current)
		} else if job.Cursor < len(job.Work) {
			retryWork(&job.Work[job.Cursor])
		}
	default:
		job.State, job.Message = "paused", judgmentPurgeMessage
	}
}
