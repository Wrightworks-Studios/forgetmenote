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

// judgmentPurgeMessage is the message of a job a purge stopped.
const judgmentPurgeMessage = "A purge of the notebook stopped this run. Continue resumes it while its sources are as they were; otherwise start a new one for the notebook as it is now."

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
			job.Fence = fence
			if !job.Cancelled && (job.State == "queued" || job.State == "running" || job.State == "paused") {
				job.State, job.Message, job.UpdatedAt = "paused", judgmentPurgeMessage, chat.Now()
			}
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
