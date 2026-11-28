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
	"os"
	"strings"
)

// A purge of a notebook redacts the notebook's judgment records while work
// that read them, or the notes, before the purge may still run on any
// gateway. Two durable fences keep such work from writing the erased content
// back.
//
// Each job records, as its Fence, the purge it was last redacted by. The
// purge sets it, and pauses a live job, in the transaction that redacts the
// job with its plan and results under the job's lock. Every write of a job,
// its plan or its results by work that holds the job as it read it (a run's
// checkpoints and results, a reconciled or undone organization action) runs
// under that lock too and is refused when the stored fence is no longer the
// one it read: before the purge it is redacted with the job, after it it is
// refused. Every other change of a job reads the job inside its transaction.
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
// judgment records with redact: it moves the notebook's fence on, then
// redacts each job with its plan and results, setting its fence and pausing
// it if it was live. A redacted result's checksum is computed again, when it
// held before, so the job still discloses it.
func (s *Service) purgeJudgmentRecords(ctx context.Context, notebook string, redact func([]byte) ([]byte, bool, error)) (int, error) {
	fence := auth.Token()
	if err := s.judgmentState.write(purgeFenceName(notebook), judgmentPurgeFence{Version: 1, Notebook: notebook, Fence: fence}); err != nil {
		return 0, err
	}
	return s.judgmentState.records.PurgeNotebook(ctx, notebook, redact, func(name string, before, after []byte) ([]byte, error) {
		switch {
		case strings.HasPrefix(name, "jobs/"):
			var job judgmentJob
			if !decision.DecodeRecord(after, &job) {
				return nil, decision.ErrStorage
			}
			if job.Fence == fence {
				// Prepared from the notebook as this purge leaves it.
				return after, nil
			}
			job.Fence = fence
			live := !job.Cancelled && (job.State == "queued" || job.State == "running")
			stopJudgmentJobForPurge(&job, !job.Automatic || !live || s.purgeLeftSources(ctx, job))
			return json.Marshal(job)
		case strings.HasPrefix(name, "results/") && !bytes.Equal(before, after):
			var was, record judgmentResultRecord
			if !decision.DecodeRecord(before, &was) || was.Hash != resultHash(was.Result) || !decision.DecodeRecord(after, &record) {
				return after, nil
			}
			record.Hash = resultHash(record.Result)
			return json.Marshal(record)
		}
		return after, nil
	})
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

// purgeLeftSources reports whether the notes a job read are as they were in
// the notebook as the purge left it: the review's pinned sources, or every
// note an organization run reads, with the changes its own actions made.
func (s *Service) purgeLeftSources(ctx context.Context, stored judgmentJob) bool {
	job := stored
	if stored.Version != 2 {
		var err error
		if job, err = s.judgmentState.readJob(stored.ID); err != nil {
			return false
		}
	}
	store, err := s.catalog.Access(job.Owner, job.Project, "read")
	if err != nil {
		return false
	}
	if job.Organization == nil {
		return validateJudgmentSources(ctx, store, job) == nil
	}
	snapshot, err := store.SnapshotScoped(ctx, "", judgmentActiveScope())
	if err != nil {
		return false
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
