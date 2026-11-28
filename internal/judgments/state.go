package judgments

import (
	"context"
	"errors"
	"forgetmenote/internal/auth"
	"forgetmenote/internal/citationchecks"
	"forgetmenote/internal/decision"
	"os"
	"sync"
)

// This directory contains gateway orchestration metadata. Notebook content and
// shared findings/proposals remain in their existing Git/workspace owners.
type judgmentState struct {
	organizationMu sync.Mutex
	records        *decision.Records
	prepare        chan struct{}
	mu             sync.Mutex
	ctx            context.Context
	cancel         context.CancelFunc
	closed         bool
	active         map[string]context.CancelFunc
	wg             sync.WaitGroup
	// consistencySynced is the instance policy revision at which this
	// gateway's consistency sync last checked every shared notebook.
	consistencySynced uint64
}
type judgmentPreferences = decision.Preferences
type judgmentUserSettings struct {
	OrganizationGeneration uint64              `json:"organizationGeneration,omitempty"`
	Version                int                 `json:"version"`
	Owner                  string              `json:"owner"`
	Settings               judgmentPreferences `json:"settings"`
}

func (j *judgmentState) organizationConsentGeneration(user string) (uint64, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var record judgmentUserSettings
	err := j.read("users/"+auth.Digest(user)+".json", &record)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	return record.OrganizationGeneration, err
}

type judgmentNotebookSettings struct {
	Organization *organizationSettings `json:"organization,omitempty"`
	Baseline     map[string]string     `json:"baseline"`
	// BaselineRevision is the commit Baseline was read at, so an automatic
	// review can tell which passages of a changed note are new.
	BaselineRevision string            `json:"baselineRevision,omitempty"`
	Observed         map[string]string `json:"observed,omitempty"`
	ObservedAt       string            `json:"observedAt,omitempty"`
	Version          int               `json:"version"`
	Notebook         string            `json:"notebook"`
	// Consistency is the mode the notebook's Owner chose. A record from
	// before modes has none and reads as its AutoChecks (mode).
	Consistency string `json:"consistency,omitempty"`
	// AutoChecks reports that automatic checks run, as EnabledBy from
	// Baseline, since EnabledAt: an automatic check queued before then
	// never runs.
	AutoChecks bool   `json:"autoChecks"`
	EnabledBy  string `json:"enabledBy,omitempty"`
	AccountID  string `json:"accountId,omitempty"`
	EnabledAt  string `json:"enabledAt,omitempty"`
}

// initState opens the records and starts the state a restart replaces.
func (s *Service) initState() error {
	records, err := decision.OpenRecords(s.db)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.judgmentState = &judgmentState{records: records, ctx: ctx, cancel: cancel, active: map[string]context.CancelFunc{}, prepare: make(chan struct{}, 1)}
	s.citations = citationchecks.New(ctx, records)
	return nil
}

func (j *judgmentState) close() {
	if j == nil {
		return
	}
	j.mu.Lock()
	j.closed = true
	j.cancel()
	for _, cancel := range j.active {
		cancel()
	}
	j.mu.Unlock()
	j.wg.Wait()
}

func (j *judgmentState) read(name string, value any) error  { return j.records.Read(name, value) }
func (j *judgmentState) write(name string, value any) error { return j.records.Write(name, value) }

// update changes a record while holding it, so a change committed through
// another gateway is never overwritten (decision.Records.Update).
func (j *judgmentState) update(name string, value any, change func(found bool) error) error {
	return j.records.Update(name, value, change)
}

func (j *judgmentState) preferences(user string) (judgmentPreferences, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	var record judgmentUserSettings
	err := j.read("users/"+auth.Digest(user)+".json", &record)
	if errors.Is(err, os.ErrNotExist) {
		return judgmentPreferences{Rerank: true, Citations: true}, nil
	}
	if err != nil || record.Version != 1 || record.Owner != user {
		return judgmentPreferences{}, decision.ErrStorage
	}
	return record.Settings, nil
}
