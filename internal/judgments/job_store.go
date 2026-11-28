package judgments

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"forgetmenote/internal/chat"
	"forgetmenote/internal/decision"
	"forgetmenote/internal/workspace"
	"maps"
	"os"
	"slices"
)

// A job is stored as two records, so a run's checkpoints rewrite only what a
// run changes, never the work it plans. plans/{id}.json, written once with the
// job, holds what its runs never change: the notes it reads and its ordered
// work as planned, and an organization run's selection, targets, scope and
// paths as they were then. jobs/{id}.json, a version-3 record, holds everything else: stable
// identity, state, counts and cursor, the work at the cursor as it stands
// (its attempt, verdict and mutation intent) and the changes an organization
// run's applied actions made to its notes and paths since the plan. A
// completed comparison's verdict is in its result record.
//
// The release before kept the whole job in one version-2 record, rewritten at
// every checkpoint. Such a record reads as it is, and the first change
// through updateJob or saveJudgmentJob writes its notes and work as the plan
// and the rest as a version-3 record, in one transaction.
const judgmentJobVersion = 3

func planName(id string) string { return "plans/" + id + ".json" }

// judgmentPlan is the record of what a job's runs never change.
type judgmentPlan struct {
	Version      int               `json:"version"`
	Job          string            `json:"job"`
	Notes        []judgmentJobNote `json:"notes"`
	Work         []judgmentJobWork `json:"work"`
	Organization *organizationPlan `json:"organization,omitempty"`
}

// organizationPlan is an organization run's notebook scope as planned: the
// notes its input selected and the parts of its organizationRun that name
// notes.
type organizationPlan struct {
	Selected []string          `json:"selected,omitempty"`
	Targets  []string          `json:"targets"`
	Allowed  []string          `json:"allowed"`
	Paths    map[string]string `json:"paths"`
}

// organizationAdvance is what one applied organization action changed in its
// run: the notes its commit wrote or removed, in order, and the new path of a
// note it moved (from its path when applied to target) or removed as a
// duplicate.
type organizationAdvance struct {
	Kind     string                   `json:"kind"`
	Path     string                   `json:"path"`
	From     string                   `json:"from,omitempty"`
	Target   string                   `json:"target,omitempty"`
	Revision string                   `json:"revision"`
	Notes    []organizationNoteChange `json:"notes"`
}

// organizationNoteChange is one note an applied action's commit wrote, with
// its new hash, or removed.
type organizationNoteChange struct {
	Path    string `json:"path"`
	Hash    string `json:"hash,omitempty"`
	Removed bool   `json:"removed,omitempty"`
}

// advanceJob applies what an applied organization action changed to job's
// notes and paths, as a later read of the job applies it to the plan.
func advanceJob(job *judgmentJob, advance organizationAdvance) {
	for _, change := range advance.Notes {
		found := slices.IndexFunc(job.Notes, func(note judgmentJobNote) bool { return note.Path == change.Path })
		if change.Removed {
			if found >= 0 {
				job.Notes = slices.Delete(job.Notes, found, found+1)
			}
			continue
		}
		note := judgmentJobNote{Path: change.Path, Revision: advance.Revision, Hash: change.Hash, CurrentHash: change.Hash}
		if found >= 0 {
			job.Notes[found] = note
		} else {
			job.Notes = append(job.Notes, note)
		}
	}
	switch advance.Kind {
	case "move":
		job.Organization.Paths[advance.Path] = advance.Target
		for i, p := range job.Organization.Allowed {
			if p == advance.From {
				job.Organization.Allowed[i] = advance.Target
			}
		}
	case "duplicate":
		job.Organization.Paths[advance.Path] = ""
	}
}

func validJudgmentJob(id string, job judgmentJob) error {
	if job.Version != 2 && job.Version != judgmentJobVersion || job.Notes == nil || job.Work == nil || job.Total != len(job.Work) || job.Current != nil {
		return decision.ErrStorage
	}
	return validJudgmentState(id, job)
}

// validJudgmentState checks what a job's own record holds, without its plan.
func validJudgmentState(id string, job judgmentJob) error {
	if job.ID != id || job.Owner == "" || job.AccountID == "" || job.Project == "" || job.RequestHash == "" || job.Inventory == "" || job.Model == "" || job.Cursor < 0 || job.Cursor > job.Total || job.Examined != job.Cursor {
		return decision.ErrStorage
	}
	switch job.State {
	case "queued", "running", "paused", "completed", "cancelled", "failed":
	default:
		return decision.ErrStorage
	}
	return nil
}

// validJudgmentRecord checks a job's record as stored: a whole version-2 job,
// or a version-3 record without what its plan holds.
func validJudgmentRecord(id string, stored judgmentJob) error {
	if stored.Version == 2 {
		return validJudgmentJob(id, stored)
	}
	if stored.Version != judgmentJobVersion || stored.Notes != nil || stored.Work != nil || (stored.Current == nil) != (stored.Cursor == stored.Total) || stored.Advances != nil && stored.Organization == nil {
		return decision.ErrStorage
	}
	if o := stored.Organization; o != nil && (o.Input.Paths != nil || o.Targets != nil || o.Allowed != nil || o.Paths != nil) {
		return decision.ErrStorage
	}
	return validJudgmentState(id, stored)
}

// storedJob is job as its version-3 record holds it.
func storedJob(job judgmentJob) judgmentJob {
	stored := job
	stored.Version = judgmentJobVersion
	stored.Notes, stored.Work, stored.Current = nil, nil, nil
	if job.Cursor < len(job.Work) {
		current := job.Work[job.Cursor]
		stored.Current = &current
	}
	if job.Organization != nil {
		run := *job.Organization
		run.Input.Paths, run.Targets, run.Allowed, run.Paths = nil, nil, nil, nil
		stored.Organization = &run
	}
	return stored
}

// jobPlan is job's notes, work and organization scope as they are now, the
// plan of a job with no advances since.
func jobPlan(job judgmentJob) judgmentPlan {
	plan := judgmentPlan{Version: 1, Job: job.ID, Notes: job.Notes, Work: job.Work}
	if o := job.Organization; o != nil {
		plan.Organization = &organizationPlan{Selected: o.Input.Paths, Targets: o.Targets, Allowed: o.Allowed, Paths: o.Paths}
	}
	return plan
}

// plannedJob is the job a version-3 record and its plan describe: the plan's
// notes and work, the record's work at the cursor, and its advances applied.
func plannedJob(id string, stored judgmentJob, plan judgmentPlan) (judgmentJob, error) {
	if err := validJudgmentRecord(id, stored); err != nil || stored.Version != judgmentJobVersion {
		return stored, decision.ErrStorage
	}
	if plan.Version != 1 || plan.Job != id || plan.Notes == nil || plan.Work == nil || len(plan.Work) != stored.Total || (plan.Organization == nil) != (stored.Organization == nil) {
		return stored, decision.ErrStorage
	}
	job := stored
	job.Notes, job.Work, job.Current = slices.Clone(plan.Notes), slices.Clone(plan.Work), nil
	if stored.Current != nil {
		if stored.Current.Kind != job.Work[stored.Cursor].Kind {
			return stored, decision.ErrStorage
		}
		job.Work[stored.Cursor] = *stored.Current
	}
	if stored.Organization != nil {
		run := *stored.Organization
		run.Input.Paths, run.Targets = plan.Organization.Selected, plan.Organization.Targets
		run.Allowed, run.Paths = slices.Clone(plan.Organization.Allowed), maps.Clone(plan.Organization.Paths)
		if run.Paths == nil && len(stored.Advances) > 0 {
			return stored, decision.ErrStorage
		}
		job.Organization = &run
		for _, advance := range stored.Advances {
			advanceJob(&job, advance)
		}
	}
	return job, validJudgmentJob(id, job)
}

// decodeJob is the job a listed job record and its plan hold.
func decodeJob(id string, body decision.Body) (judgmentJob, error) {
	var stored judgmentJob
	if err := body.Decode(&stored); err != nil {
		return stored, err
	}
	if stored.Version == 2 {
		return stored, validJudgmentJob(id, stored)
	}
	var plan judgmentPlan
	if body.Companion == nil || body.Companion.Decode(&plan) != nil {
		return stored, decision.ErrStorage
	}
	return plannedJob(id, stored, plan)
}

// readJob reads a stored job with its plan, in one query.
func (j *judgmentState) readJob(id string) (judgmentJob, error) {
	if !judgmentJobID(id) {
		return judgmentJob{}, chat.ErrNotFound
	}
	bodies, err := j.records.ListWith(jobName(id), "plans", nil, 1)
	if err != nil {
		return judgmentJob{}, err
	}
	if len(bodies) == 0 || bodies[0].Name != jobName(id) {
		return judgmentJob{}, chat.ErrNotFound
	}
	return decodeJob(id, bodies[0])
}

// readJobState reads only a job's own record, enough for its state, cursor,
// counts and cancellation; a version-3 job read so has no notes or work.
func (j *judgmentState) readJobState(id string) (judgmentJob, error) {
	var job judgmentJob
	if !judgmentJobID(id) {
		return job, chat.ErrNotFound
	}
	if err := j.read(jobName(id), &job); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return job, chat.ErrNotFound
		}
		return job, err
	}
	return job, validJudgmentRecord(id, job)
}

// heldJob reads a job inside tx, which holds its record, and reports whether
// the record is version 2, which holds the whole job.
func heldJob(tx decision.Tx, id string) (judgmentJob, bool, error) {
	var stored judgmentJob
	if err := tx.Read(jobName(id), &stored); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return stored, false, chat.ErrNotFound
		}
		return stored, false, err
	}
	if stored.Version == 2 {
		return stored, true, validJudgmentJob(id, stored)
	}
	var plan judgmentPlan
	if err := tx.Read(planName(id), &plan); err != nil {
		return stored, false, decision.ErrStorage
	}
	job, err := plannedJob(id, stored, plan)
	return job, false, err
}

// putJob writes job's version-3 record inside tx. whole, a version-2 record's
// encoded notes and work, is written as its plan first.
func putJob(tx decision.Tx, job judgmentJob, whole json.RawMessage) error {
	if whole != nil {
		if err := tx.Write(planName(job.ID), whole); err != nil {
			return err
		}
	}
	return tx.Write(jobName(job.ID), storedJob(job))
}

// updateJob changes a stored job while holding its record, so a cancellation
// or checkpoint committed through another gateway is never overwritten, and
// returns the job as stored. Nothing is written when change fails or leaves
// the job's record as it was.
func (j *judgmentState) updateJob(id string, change func(*judgmentJob) error) (judgmentJob, error) {
	var job judgmentJob
	if !judgmentJobID(id) {
		return job, chat.ErrNotFound
	}
	err := j.records.Change(jobName(id), func(tx decision.Tx) error {
		held, version2, err := heldJob(tx, id)
		if err != nil {
			return err
		}
		// Encode before change, which may change the work at the cursor in place.
		var whole json.RawMessage
		if version2 {
			if whole, err = json.Marshal(jobPlan(held)); err != nil {
				return err
			}
		}
		before, err := json.Marshal(storedJob(held))
		if err != nil {
			return err
		}
		job = held
		if err = change(&job); err != nil {
			return err
		}
		after, err := json.Marshal(storedJob(job))
		if err != nil {
			return err
		}
		if !version2 && bytes.Equal(before, after) {
			return nil
		}
		return putJob(tx, job, whole)
	})
	return job, err
}

// replaceJob checkpoints a runner's copy of a job, whose plan it read, while
// holding the job's record. ready sees the job's own record as stored and may
// finish the copy; its error leaves the record as it was. Only the job's own
// record is read and written, unless it is version 2.
func (j *judgmentState) replaceJob(job *judgmentJob, ready func(stored judgmentJob) error) error {
	if !judgmentJobID(job.ID) {
		return chat.ErrNotFound
	}
	return j.records.Change(jobName(job.ID), func(tx decision.Tx) error {
		var stored judgmentJob
		if err := tx.Read(jobName(job.ID), &stored); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return chat.ErrNotFound
			}
			return err
		}
		if err := validJudgmentRecord(job.ID, stored); err != nil {
			return err
		}
		if stored.Fence != job.Fence {
			return errJudgmentJobPurged
		}
		if err := ready(stored); err != nil {
			return err
		}
		if stored.Total != len(job.Work) {
			return decision.ErrStorage
		}
		var whole json.RawMessage
		if stored.Version == 2 {
			var err error
			if whole, err = json.Marshal(jobPlan(stored)); err != nil {
				return err
			}
		}
		return putJob(tx, *job, whole)
	})
}

// writeResult saves record, a result of job, while holding the job's record,
// as the job's plan and results are written: refused with
// errJudgmentJobPurged when a purge has stopped the job since it was read,
// or with ready's error, which sees the job's own record as stored.
func (j *judgmentState) writeResult(job judgmentJob, record judgmentResultRecord, ready func(tx decision.Tx, stored judgmentJob) error) error {
	if !judgmentJobID(job.ID) {
		return chat.ErrNotFound
	}
	return j.records.Change(jobName(job.ID), func(tx decision.Tx) error {
		var stored judgmentJob
		if err := tx.Read(jobName(job.ID), &stored); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return chat.ErrNotFound
			}
			return err
		}
		if err := validJudgmentRecord(job.ID, stored); err != nil {
			return err
		}
		if stored.Fence != job.Fence {
			return errJudgmentJobPurged
		}
		if err := ready(tx, stored); err != nil {
			return err
		}
		return tx.Write(resultName(job.ID, record.Index), record)
	})
}

// insertJob stores a new job and its plan unless its operation already has a
// job, which it returns instead, refusing a different request under the same
// operation. admit runs only for a new job, while its record is held.
func (j *judgmentState) insertJob(job judgmentJob, admit func() error) (judgmentJob, error) {
	var stored judgmentJob
	err := j.records.Change(jobName(job.ID), func(tx decision.Tx) error {
		held, _, err := heldJob(tx, job.ID)
		if err == nil {
			if held.RequestHash != job.RequestHash {
				return workspace.ErrConflict
			}
			stored = held
			return nil
		}
		if !errors.Is(err, chat.ErrNotFound) {
			return err
		}
		fence, err := heldPurgeFence(tx, job.Project)
		if err != nil {
			return err
		}
		if fence != job.Fence {
			return fmt.Errorf("%w: the notebook was purged while the job was prepared; start it again", workspace.ErrConflict)
		}
		if err = admit(); err != nil {
			return err
		}
		job.Version = judgmentJobVersion
		if err = validJudgmentJob(job.ID, job); err != nil {
			return err
		}
		if err = tx.Write(planName(job.ID), jobPlan(job)); err != nil {
			return err
		}
		if err = tx.Write(jobName(job.ID), storedJob(job)); err != nil {
			return err
		}
		stored = job
		return nil
	})
	return stored, err
}
