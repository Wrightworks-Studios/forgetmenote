package decision

import (
	"context"
	"sync"
	"time"

	"github.com/Wrightworks-Studios/forgetmenote-core/decide"
)

type Evaluation struct {
	Scope      decide.Scope
	Request    decide.Request
	LocalOnly  bool
	Background bool
	// Check revalidates actor, permission, source classification and exact evidence
	// revision. It runs before every outbound attempt and before returning results.
	Check func(context.Context) error
}
type Service struct {
	provider                               provider
	config                                 *Config
	ledger                                 *Ledger
	mu                                     sync.Mutex
	active, background, waitingInteractive int
	changed                                chan struct{}
	ctx                                    context.Context
	cancel                                 context.CancelFunc
	closed                                 bool
	wg                                     sync.WaitGroup
}

// A provider owns its transport and uses its wire format from decide. The
// service keeps authorization checks and concurrency; decide.Run makes the
// attempts, with retries and durable accounting in the ledger.
type provider interface {
	prepare(decide.Request) ([]byte, int64, error)
	call(context.Context, []byte, decide.Request) (decide.Result, bool, error)
	close()
}

func New(c Config, ledger *Ledger, localOnly bool) (*Service, error) {
	if !c.Enabled {
		return nil, ErrDisabled
	}
	if err := c.Validate(localOnly); err != nil {
		return nil, err
	}
	client, err := newTypeSafeClient(&c)
	if err != nil {
		return nil, err
	}
	if ledger == nil {
		return nil, ErrStorage
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{provider: client, config: &c, ledger: ledger, changed: make(chan struct{}), ctx: ctx, cancel: cancel}, nil
}
func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.cancel()
	s.signal()
	s.mu.Unlock()
	s.wg.Wait()
	s.provider.close()
}
func (s *Service) signal() { close(s.changed); s.changed = make(chan struct{}) }
func (s *Service) acquire(ctx context.Context, background bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !background {
		s.waitingInteractive++
		defer func() { s.waitingInteractive--; s.signal() }()
	}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.closed {
			return ErrDisabled
		}
		ceiling := s.config.Limits.Concurrent
		if s.active < ceiling && (!background || s.waitingInteractive == 0 && s.background < max(1, ceiling-1)) {
			s.active++
			if background {
				s.background++
			}
			s.wg.Add(1)
			return nil
		}
		changed := s.changed
		s.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-changed:
		}
		s.mu.Lock()
	}
}
func (s *Service) release(background bool) {
	s.mu.Lock()
	s.active--
	if background {
		s.background--
	}
	s.signal()
	s.mu.Unlock()
	s.wg.Done()
}
func (s *Service) Evaluate(ctx context.Context, e Evaluation) (decide.Result, error) {
	if e.LocalOnly {
		return decide.Result{}, ErrLocalOnly
	}
	if s == nil {
		return decide.Result{}, ErrDisabled
	}
	if e.Check == nil || !validScope(e.Scope) {
		return decide.Result{}, decide.Fail("scope", decide.ErrInvalid)
	}
	cfg := *s.config
	raw, estimate, err := s.provider.prepare(e.Request)
	if err != nil {
		return decide.Result{}, decide.Fail("prepare", err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Limits.TimeoutSeconds)*time.Second)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if err = s.acquire(ctx, e.Background); err != nil {
		return decide.Result{}, decide.Fail("queue", err)
	}
	defer s.release(e.Background)
	return decide.Run(ctx, attempts{s.ledger, cfg}, decide.Attempts{
		Scope: e.Scope, Request: raw, Estimate: estimate, Retries: cfg.Limits.Retries, Check: e.Check,
		Call: func(ctx context.Context) (decide.Result, bool, error) { return s.provider.call(ctx, raw, e.Request) },
	})
}

// attempts is the Postgres ledger as Run sees it, for one configuration.
type attempts struct {
	ledger *Ledger
	config Config
}

func (a attempts) Reserve(scope decide.Scope, attempt int, request []byte, estimate int64) (string, error) {
	return a.ledger.reserve(scope, attempt, request, estimate, a.config)
}
func (a attempts) Settle(id string, result decide.Result) error { return a.ledger.settle(id, result) }
