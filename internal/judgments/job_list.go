package judgments

import (
	"forgetmenote/internal/decision"
	"github.com/Wrightworks-Studios/forgetmenote-core/decide"
	"maps"
	"strings"
	"time"
)

// judgmentJobLimit bounds the jobs stored, and so what one listing reads: a new
// job is admitted while fewer are stored.
const judgmentJobLimit = 2000

func judgmentJobTime(job judgmentJob) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, job.UpdatedAt)
	return at
}

// scanJobs reads the stored jobs whose records contain fields in one query,
// without judgmentState.mu, for what a job's own record holds: a version-3
// job comes without its notes and work. It skips and counts records that are
// not valid jobs, and reports more when over judgmentJobLimit match,
// returning the first judgmentJobLimit by name.
func (j *judgmentState) scanJobs(fields map[string]any) (jobs []judgmentJob, invalid int, more bool, err error) {
	return j.listJobs(fields, false)
}

// listJobs is scanJobs reading, with planned, each job's plan in the same
// query, for whole jobs.
func (j *judgmentState) listJobs(fields map[string]any, planned bool) (jobs []judgmentJob, invalid int, more bool, err error) {
	kind := ""
	if planned {
		kind = "plans"
	}
	bodies, err := j.records.ListWith("jobs/", kind, fields, judgmentJobLimit)
	if err != nil {
		return nil, 0, false, err
	}
	if len(bodies) > judgmentJobLimit {
		bodies, more = bodies[:judgmentJobLimit], true
	}
	jobs = make([]judgmentJob, 0, len(bodies))
	for _, body := range bodies {
		id, ok := strings.CutSuffix(strings.TrimPrefix(body.Name, "jobs/"), ".json")
		if !ok || strings.Contains(id, "/") {
			continue
		}
		var job judgmentJob
		if planned {
			job, err = decodeJob(id, body)
		} else if err = body.Decode(&job); err == nil {
			err = validJudgmentRecord(id, job)
		}
		if err != nil {
			invalid++
			continue
		}
		jobs = append(jobs, job)
	}
	return jobs, invalid, more, nil
}

// jobs reads every stored job whose record contains fields, whole, for a
// caller that must see each one.
func (j *judgmentState) jobs(fields map[string]any) ([]judgmentJob, error) {
	jobs, invalid, more, err := j.listJobs(fields, true)
	switch {
	case err != nil:
		return nil, err
	case invalid > 0:
		return nil, decision.ErrStorage
	case more:
		return nil, decide.ErrLimit
	}
	return jobs, nil
}

// running returns the jobs a runner on this gateway holds.
func (j *judgmentState) running() map[string]bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	ids := map[string]bool{}
	for key := range j.active {
		if id, ok := strings.CutPrefix(key, "job:"); ok {
			ids[id] = true
		}
	}
	return ids
}

// jobsAndRunners lists jobs as jobs does, with the ones a runner on this
// gateway held before or after the read, so a job that starts or finishes
// meanwhile is not shown as interrupted.
func (j *judgmentState) jobsAndRunners(fields map[string]any) ([]judgmentJob, map[string]bool, error) {
	active := j.running()
	jobs, err := j.jobs(fields)
	maps.Copy(active, j.running())
	return jobs, active, err
}

// readJobAndRunner is jobsAndRunners for one job.
func (j *judgmentState) readJobAndRunner(id string) (judgmentJob, bool, error) {
	before := j.running()[id]
	job, err := j.readJob(id)
	return job, before || j.running()[id], err
}
