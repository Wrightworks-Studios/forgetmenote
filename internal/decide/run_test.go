package decide

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// memoryLedger is a Ledger in memory, as an app on a device might keep one.
type memoryLedger struct {
	attempts              []*attempt
	reserveErr, settleErr error
}
type attempt struct {
	id, status string
	usage      *Usage
}

func (l *memoryLedger) Reserve(scope Scope, n int, request []byte, estimate int64) (string, error) {
	if l.reserveErr != nil {
		return "", l.reserveErr
	}
	id := fmt.Sprintf("%s/%d", scope.Operation, n)
	for _, a := range l.attempts {
		if a.id == id {
			return "", ErrAlreadyAttempted
		}
	}
	l.attempts = append(l.attempts, &attempt{id: id, status: "reserved"})
	return id, nil
}
func (l *memoryLedger) Settle(id string, result Result) error {
	if l.settleErr != nil {
		return l.settleErr
	}
	for _, a := range l.attempts {
		if a.id == id && a.status == "reserved" {
			a.status, a.usage = "unknown", result.Usage
			if result.Usage != nil {
				a.status = "settled"
			}
			return nil
		}
	}
	return ErrAlreadyAttempted
}
func (l *memoryLedger) statuses() []string {
	var out []string
	for _, a := range l.attempts {
		out = append(out, a.status)
	}
	return out
}

var answered = Result{Model: "jev-1.13.0", Answers: map[string]Answer{"support": {Type: Boolean}}, Usage: &Usage{321, 17}}

func attempts(l *memoryLedger, calls ...func() (Result, bool, error)) Attempts {
	n := 0
	return Attempts{
		Scope:    Scope{Actor: "alice", Notebook: "notebook", Feature: "citations", Run: "run", Operation: "claim-1"},
		Request:  []byte(`{"model":"jev-1.13.0"}`),
		Estimate: 500,
		Check:    func(context.Context) error { return nil },
		Call: func(context.Context) (Result, bool, error) {
			if l.attempts[len(l.attempts)-1].status != "reserved" {
				panic("an attempt was sent before it was reserved")
			}
			n++
			return calls[n-1]()
		},
	}
}

func TestRunReservesEachAttemptAndChecksAgainBeforeAnswering(t *testing.T) {
	l := &memoryLedger{}
	a := attempts(l,
		func() (Result, bool, error) { return Result{}, true, &StatusError{Code: 429, Err: ErrUnavailable} },
		func() (Result, bool, error) { return answered, false, nil })
	a.Retries = 1
	checks := 0
	a.Check = func(context.Context) error { checks++; return nil }
	result, err := Run(t.Context(), l, a)
	if err != nil || result.Usage == nil || *result.Usage != (Usage{321, 17}) {
		t.Fatalf("%+v %v", result, err)
	}
	if got := fmt.Sprint(l.statuses()); got != "[unknown settled]" || checks != 3 {
		t.Fatalf("attempts %s, %d checks", got, checks)
	}
	a = attempts(l, func() (Result, bool, error) { return answered, false, nil })
	if _, err = Run(t.Context(), l, a); !errors.Is(err, ErrAlreadyAttempted) || len(l.attempts) != 2 {
		t.Fatalf("replayed a recorded operation: %v", err)
	}
}

func TestRunSettlesPaidUsageOfARefusedAnswer(t *testing.T) {
	l := &memoryLedger{}
	refused := Result{Model: "jev-1.13.0", Usage: &Usage{876, 54}}
	result, err := Run(t.Context(), l, attempts(l, func() (Result, bool, error) { return refused, false, ErrInvalid }))
	if !errors.Is(err, ErrInvalid) || len(result.Answers) > 0 || l.attempts[0].status != "settled" || *l.attempts[0].usage != (Usage{876, 54}) {
		t.Fatalf("%+v %v %+v", result, err, l.attempts[0])
	}
}

func TestRunReportsTheStepThatFailed(t *testing.T) {
	denied := errors.New("synthetic permission change")
	storage := errors.New("synthetic storage failure")
	cases := []struct {
		name      string
		prepare   func(*memoryLedger, *Attempts, context.CancelFunc)
		call      func() (Result, bool, error)
		want      error
		failure   Failure
		attempted []string
	}{
		{"provider", nil, func() (Result, bool, error) { return Result{}, false, &StatusError{Code: 401, Err: ErrUnavailable} }, ErrUnavailable, Failure{Step: "provider", Status: 401}, []string{"unknown"}},
		{"retry refused", func(_ *memoryLedger, a *Attempts, _ context.CancelFunc) { a.Retries = 2 }, func() (Result, bool, error) { return Result{}, false, ErrUnavailable }, ErrUnavailable, Failure{Step: "provider"}, []string{"unknown"}},
		{"check", func(_ *memoryLedger, a *Attempts, _ context.CancelFunc) {
			a.Check = func(context.Context) error { return denied }
		}, nil, denied, Failure{Step: "check"}, nil},
		{"reserve", func(l *memoryLedger, _ *Attempts, _ context.CancelFunc) { l.reserveErr = ErrLimit }, nil, ErrLimit, Failure{Step: "reserve"}, nil},
		{"settle", func(l *memoryLedger, _ *Attempts, _ context.CancelFunc) { l.settleErr = storage }, func() (Result, bool, error) { return answered, false, nil }, storage, Failure{Step: "settle"}, []string{"reserved"}},
		{"stale after call", func(l *memoryLedger, a *Attempts, _ context.CancelFunc) {
			a.Check = func(context.Context) error {
				if len(l.attempts) > 0 {
					return denied
				}
				return nil
			}
		}, func() (Result, bool, error) { return answered, false, nil }, denied, Failure{Step: "check"}, []string{"settled"}},
		{"cancelled during final check", func(l *memoryLedger, a *Attempts, cancel context.CancelFunc) {
			a.Check = func(context.Context) error {
				if len(l.attempts) > 0 {
					cancel()
				}
				return nil
			}
		}, func() (Result, bool, error) { return answered, false, nil }, context.Canceled, Failure{Step: "deadline"}, []string{"settled"}},
		{"cancelled before", func(_ *memoryLedger, _ *Attempts, cancel context.CancelFunc) { cancel() }, nil, context.Canceled, Failure{Step: "deadline"}, nil},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			l := &memoryLedger{}
			a := attempts(l, tt.call)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.prepare != nil {
				tt.prepare(l, &a, cancel)
			}
			result, err := Run(ctx, l, a)
			failure, ok := Failed(err)
			if !errors.Is(err, tt.want) || err.Error() != tt.want.Error() || !ok || failure != tt.failure || len(result.Answers) > 0 {
				t.Fatalf("%+v %v %+v", result, err, failure)
			}
			if got := l.statuses(); fmt.Sprint(got) != fmt.Sprint(tt.attempted) {
				t.Fatalf("attempts %v", got)
			}
		})
	}
	if f, ok := Failed(ErrLimit); ok || f != (Failure{}) {
		t.Fatalf("a bare error named a step: %+v", f)
	}
	if f, _ := Failed(Fail("queue", fmt.Errorf("wrapped: %w", &StatusError{Code: 529, Err: ErrUnavailable}))); f != (Failure{Step: "queue", Status: 529}) {
		t.Fatalf("status lost: %+v", f)
	}
}
