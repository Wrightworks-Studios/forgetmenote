package judgments

import (
	"context"
	"errors"
	"forgetmenote/internal/catalog"
	"forgetmenote/internal/chat"
	"forgetmenote/internal/webcore"
	"forgetmenote/internal/workspace"
	"log/slog"
	"net/http"
	"time"
)

// Each notebook has a consistency mode: the instance policy's once it is
// adopted, otherwise the one its Owner chose. Off refuses every consistency
// check, manual checks only when someone asks, and automatic also checks
// committed changes, from a baseline taken when automatic checks were turned
// on. A notebook starts off.

var (
	errConsistencyOff          = webcore.Error{Status: http.StatusConflict, Code: "consistency_off", Message: "Consistency checks are off in this notebook, so this check does not run."}
	errAutomaticConsistencyOff = webcore.Error{Status: http.StatusConflict, Code: "consistency_off", Message: "Automatic consistency checks of this notebook were turned off after this check was queued, so it does not run."}
	errConsistencyManaged      = webcore.Error{Status: http.StatusConflict, Code: "consistency_managed", Message: "Administration sets this notebook's consistency checks under AI features."}
	errConsistencyWorkChanged  = webcore.Error{Status: http.StatusConflict, Code: "conflict", Message: "The notebook changed after its comparisons were counted. Check consistency again to see the new count."}
)

// mode is the consistency mode a record holds. Automatic checks an earlier
// instance policy turned on, as the instance, read as off.
func (n judgmentNotebookSettings) mode() string {
	switch {
	case n.Consistency != "":
		return n.Consistency
	case n.AutoChecks && n.EnabledBy != catalog.Bootstrap:
		return catalog.ConsistencyAutomatic
	}
	return catalog.ConsistencyOff
}

// consistencyMode is a notebook's consistency mode and its judgment settings.
func (s *Service) consistencyMode(project string) (string, judgmentNotebookSettings, error) {
	settings, err := s.loadJudgmentNotebook(project)
	if err != nil {
		return "", settings, err
	}
	if policy, managed := s.catalog.AISettings(); managed {
		return policy.ConsistencyMode(project), settings, nil
	}
	return settings.mode(), settings, nil
}

// checksAutomatically reports whether settings run automatic checks of their
// notebook in mode. Under the instance policy they run only as the instance,
// from a baseline the policy recorded, and only in a shared notebook.
func (s *Service) checksAutomatically(mode string, settings judgmentNotebookSettings) bool {
	if mode != catalog.ConsistencyAutomatic || !settings.AutoChecks || settings.mode() != catalog.ConsistencyAutomatic {
		return false
	}
	if _, managed := s.catalog.AISettings(); managed {
		return settings.EnabledBy == catalog.Bootstrap && s.catalog.OrdinaryNotebook(settings.Notebook)
	}
	return true
}

// admitConsistency refuses a consistency check its notebook's mode does not
// allow: any while the mode is off, and an automatic one unless automatic
// checks run as its owner and were turned on before it was queued. Each
// start, Continue, scheduler launch and paid comparison passes it.
func (s *Service) admitConsistency(job judgmentJob) error {
	return s.consistencyAdmission()(job)
}

// consistencyAdmission is admitConsistency reading each notebook's settings
// once, for a pass over many jobs.
func (s *Service) consistencyAdmission() func(judgmentJob) error {
	type notebook struct {
		mode     string
		settings judgmentNotebookSettings
		err      error
	}
	read := map[string]notebook{}
	return func(job judgmentJob) error {
		if job.Kind != "consistency" || job.Organization != nil {
			return nil
		}
		n, ok := read[job.Project]
		if !ok {
			n.mode, n.settings, n.err = s.consistencyMode(job.Project)
			read[job.Project] = n
		}
		if n.err != nil {
			return n.err
		}
		return s.admitConsistencyIn(job, n.mode, n.settings)
	}
}

func (s *Service) admitConsistencyIn(job judgmentJob, mode string, settings judgmentNotebookSettings) error {
	if mode == catalog.ConsistencyOff {
		return errConsistencyOff
	}
	if !job.Automatic {
		return nil
	}
	if !s.checksAutomatically(mode, settings) || queuedBefore(job, settings.EnabledAt) {
		return errAutomaticConsistencyOff
	}
	if settings.AccountID != job.AccountID || settings.EnabledBy != job.Owner {
		return workspace.ErrForbidden
	}
	return nil
}

// consistencyRefusal is the refusal admitConsistency gives a check its
// notebook's mode does not admit, if err is one.
func consistencyRefusal(err error) (webcore.Error, bool) {
	var refusal webcore.Error
	return refusal, errors.As(err, &refusal) && refusal.Code == errConsistencyOff.Code
}

// settleRefusedConsistency durably settles stored consistency checks their
// notebooks' modes refuse, so none waits in the queue or holds a place under
// judgmentJobLimit for good. An automatic check, which no later mode admits
// (turning automatic checks on again records a new enabledAt), is cancelled
// with the reason, so retention removes it in time; a running one only once
// no runner can still hold it. A person's queued check is paused with the
// reason, so Continue resumes it once the mode allows; a paused or running
// one is left as it is. It calls no judge.
func (s *Service) settleRefusedConsistency(jobs []judgmentJob) {
	admit := s.consistencyAdmission()
	for _, job := range jobs {
		refusal, refused := consistencyRefusal(admit(job))
		if !refused || !job.Automatic && job.State != "queued" {
			continue
		}
		// A runner on any gateway may hold a running job; its own admission
		// stops it before its next paid comparison. One that no runner has
		// checkpointed for judgmentRunnerGone was left by a gateway that
		// stopped.
		if job.State == "running" && time.Since(judgmentJobTime(job)) < judgmentRunnerGone {
			continue
		}
		if err := s.settleRefusedCheck(job, refusal); err != nil {
			slog.Warn("refused consistency check not settled", "job", job.ID, "error", err)
		}
	}
}

func (s *Service) settleRefusedCheck(job judgmentJob, refusal webcore.Error) error {
	s.judgmentState.mu.Lock()
	defer s.judgmentState.mu.Unlock()
	// A runner here stops at its next check and pauses the job itself.
	if s.judgmentState.active["job:"+job.ID] != nil {
		return nil
	}
	_, err := s.judgmentState.updateJob(job.ID, func(stored *judgmentJob) error {
		// A runner that checkpointed since the job was read still holds it.
		if stored.Cancelled || stored.State != job.State || stored.UpdatedAt != job.UpdatedAt {
			return errJudgmentJobIdle
		}
		if stored.Automatic {
			stored.Cancelled, stored.State, stored.Message = true, "cancelled", refusal.Message
		} else {
			stored.State = "paused"
			stored.Message = "Consistency checks were turned off in this notebook, so this check does not run until they are on again; then Continue it."
		}
		stored.UpdatedAt = chat.Now()
		return nil
	})
	if errors.Is(err, errJudgmentJobIdle) || errors.Is(err, chat.ErrNotFound) {
		return nil
	}
	return err
}

// judgmentRunnerGone is how long a running job goes without a checkpoint
// before no runner can still hold it: a run's batch ends after judgmentBatch,
// and its runner then checkpoints the job or lets it go.
const judgmentRunnerGone = 5 * judgmentBatch

// settleRefusedAutomaticConsistency settles the automatic consistency checks
// that wait, paused or interrupted, as well as queued, and that their
// notebooks' modes no longer admit, such as those an earlier instance policy
// queued for every notebook.
func (s *Service) settleRefusedAutomaticConsistency() {
	for _, state := range []string{"queued", "running", "paused"} {
		jobs, invalid, more, err := s.judgmentState.scanJobs(map[string]any{"kind": "consistency", "automatic": true, "cancelled": false, "state": state})
		if err != nil || invalid > 0 || more {
			slog.Warn("automatic consistency checks not fully read", "state", state, "invalid", invalid, "more", more, "error", err)
		}
		s.settleRefusedConsistency(jobs)
	}
}

// queuedBefore reports whether job was queued before enabledAt. Automatic
// checks turned on before the time was recorded admit their earlier jobs.
func queuedBefore(job judgmentJob, enabledAt string) bool {
	if enabledAt == "" {
		return false
	}
	enabled, err := time.Parse(time.RFC3339Nano, enabledAt)
	created, createdErr := time.Parse(time.RFC3339Nano, job.CreatedAt)
	return err != nil || createdErr != nil || created.Before(enabled)
}

// setConsistency records mode as an Owner's choice for a notebook. Once the
// instance policy is adopted only it sets modes, so the choice is refused,
// here and again while the notebook's record is held.
func (s *Service) setConsistency(ctx context.Context, project, user, mode string) (judgmentNotebookSettings, error) {
	unmanaged := func() error {
		if _, managed := s.catalog.AISettings(); managed {
			return errConsistencyManaged
		}
		return nil
	}
	if err := unmanaged(); err != nil {
		return judgmentNotebookSettings{}, err
	}
	return s.recordConsistency(ctx, project, user, mode, unmanaged)
}

// recordConsistency records mode for a notebook as user, once admit, run while
// the record is held, allows it. Turning automatic checks on takes the
// notebook's current notes as their baseline and starts no check; any other
// mode stops them, so turning them on again takes a new baseline.
func (s *Service) recordConsistency(ctx context.Context, project, user, mode string, admit func() error) (judgmentNotebookSettings, error) {
	account, err := s.catalog.Account(user)
	if err != nil {
		return judgmentNotebookSettings{}, err
	}
	current, err := s.loadJudgmentNotebook(project)
	if err != nil {
		return current, err
	}
	running := func(n judgmentNotebookSettings) bool {
		return n.AutoChecks && n.mode() == catalog.ConsistencyAutomatic && n.EnabledBy == user
	}
	// The baseline is read before the record is held, so the notebook's
	// snapshot holds no database connection.
	var baseline map[string]string
	baselineRevision := ""
	if mode == catalog.ConsistencyAutomatic && !running(current) {
		store, err := s.catalog.Access(user, project, "owner")
		if err != nil {
			return current, err
		}
		snapshot, err := store.SnapshotScoped(ctx, "", judgmentActiveScope())
		if err != nil {
			return current, err
		}
		baseline, baselineRevision = map[string]string{}, snapshot.Revision
		for _, file := range snapshot.Files {
			baseline[file.Path] = file.Hash
		}
	}
	s.judgmentState.mu.Lock()
	defer s.judgmentState.mu.Unlock()
	// Change the current record so concurrent organization updates survive.
	return s.judgmentState.updateNotebook(project, func(n *judgmentNotebookSettings, _ bool) error {
		if err := admit(); err != nil {
			return err
		}
		if mode != catalog.ConsistencyAutomatic {
			n.AutoChecks = false
			n.Baseline, n.BaselineRevision, n.EnabledAt = nil, "", ""
			n.Observed, n.ObservedAt = nil, ""
		} else if !running(*n) {
			// Another gateway turned automatic checks off after the read above.
			if baseline == nil {
				return workspace.ErrConflict
			}
			n.AutoChecks = true
			n.Baseline, n.BaselineRevision, n.EnabledAt = baseline, baselineRevision, chat.Now()
			n.Observed, n.ObservedAt = nil, ""
		}
		n.Consistency, n.EnabledBy, n.AccountID = mode, user, account.ID
		return nil
	})
}

// SyncInstanceConsistency applies the instance policy's consistency modes to
// the automatic checks of every shared notebook: one the policy checks
// automatically gets a baseline when the policy turns that on, and automatic
// checks the policy no longer gives a notebook stop. It starts no check. The
// instance runs it once per scheduler pass and after each policy save.
//
// Only the sync arms and stops the instance's automatic checks, so once a pass
// at a policy revision has checked every shared notebook, later passes at that
// revision read only the notebooks the policy checks automatically: at idle,
// with none, a pass reads nothing.
func (s *Service) SyncInstanceConsistency(ctx context.Context) {
	policy, managed := s.catalog.AISettings()
	if !managed {
		return
	}
	s.judgmentState.mu.Lock()
	synced := s.judgmentState.consistencySynced == policy.Revision
	s.judgmentState.mu.Unlock()
	complete := true
	for _, project := range s.catalog.List(catalog.Bootstrap) {
		if ctx.Err() != nil {
			return
		}
		if !project.Ordinary() || synced && policy.ConsistencyMode(project.ID) != catalog.ConsistencyAutomatic {
			continue
		}
		if err := s.syncNotebookConsistency(ctx, policy, project.ID); err != nil {
			complete = false
		}
	}
	if complete {
		s.judgmentState.mu.Lock()
		s.judgmentState.consistencySynced = policy.Revision
		s.judgmentState.mu.Unlock()
	}
}

// syncNotebookConsistency applies policy to one notebook's automatic checks.
func (s *Service) syncNotebookConsistency(ctx context.Context, policy catalog.AISettings, project string) error {
	settings, err := s.loadJudgmentNotebook(project)
	if err != nil {
		return err
	}
	automatic := policy.ConsistencyMode(project) == catalog.ConsistencyAutomatic && s.catalog.OrdinaryNotebook(project)
	instance := settings.AutoChecks && settings.EnabledBy == catalog.Bootstrap
	policyOnly := func() error { return nil }
	switch {
	case automatic && !(instance && settings.Consistency == catalog.ConsistencyAutomatic):
		_, err = s.recordConsistency(ctx, project, catalog.Bootstrap, catalog.ConsistencyAutomatic, policyOnly)
	case !automatic && instance:
		_, err = s.recordConsistency(ctx, project, catalog.Bootstrap, catalog.ConsistencyOff, policyOnly)
	}
	return err
}

// judgmentJobPreview counts the comparisons a review would make, through the
// job's own admission and candidate preparation, so a person can confirm a
// run before it starts. It stores nothing, makes no paid call and records no
// usage.
func (s *Service) judgmentJobPreview(w http.ResponseWriter, r *http.Request) {
	user, err := s.hooks.Identity(r)
	if err != nil {
		webcore.Fail(w, err)
		return
	}
	var input JobInput
	if !webcore.Decode(w, r, &input) {
		return
	}
	if err = s.outgoing.Check(); err != nil {
		webcore.Fail(w, err)
		return
	}
	input.OperationID = "preview"
	_, store, _, err := s.admitJudgmentJob(r.Context(), user, webcore.NotebookID(r.Context()), input, false)
	if err != nil {
		webcore.Fail(w, err)
		return
	}
	select {
	case s.judgmentState.prepare <- struct{}{}:
	case <-r.Context().Done():
		webcore.Fail(w, r.Context().Err())
		return
	}
	job, err := buildJudgmentJob(r.Context(), store, input, nil, nil)
	<-s.judgmentState.prepare
	if errors.Is(err, errJudgmentAuditCapacity) {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		webcore.Fail(w, err)
		return
	}
	webcore.JSON(w, map[string]any{"kind": input.Kind, "total": len(job.Work), "notes": len(job.Notes)})
}
