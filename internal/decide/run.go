package decide

import (
	"context"
	"errors"
	"time"
)

// Scope is trusted orchestration metadata, never model-selected. Operation is a
// stable checkpoint identity; retries receive separate attempt numbers.
type Scope struct {
	Actor     string `json:"actor"`
	Notebook  string `json:"notebook"`
	Feature   string `json:"feature"`
	Run       string `json:"run"`
	Chat      string `json:"chat,omitempty"`
	Operation string `json:"operation"`
}

// Ledger journals paid attempts durably. Reserve records an attempt before it
// is sent and returns its ID; it refuses an attempt of a scope that was
// reserved before with ErrAlreadyAttempted, even after a restart, and fails
// closed when it cannot record. It may keep a hash of the request, never the
// request. Settle records what the provider reported for a reserved attempt:
// with usage it is settled, without usage its cost stays unknown.
type Ledger interface {
	Reserve(scope Scope, attempt int, request []byte, estimate int64) (string, error)
	Settle(id string, result Result) error
}

// Attempts describes the paid attempts for one encoded request.
type Attempts struct {
	Scope    Scope
	Request  []byte
	Estimate int64
	// Retries is how many attempts may follow the first, each after a failure
	// that Call says may be retried.
	Retries int
	// Check revalidates actor, permission, source classification and exact
	// evidence revision. It must not be nil.
	Check func(context.Context) error
	// Call sends one attempt and reports whether its failure may be retried.
	Call func(context.Context) (Result, bool, error)
}

// Run makes the attempts. Before each one it runs Check and reserves the
// attempt in ledger; after it, it settles the attempt with whatever the
// provider reported, before looking at the answer. A successful answer is
// returned only when Check passes again within ctx's deadline. A retry waits
// 250 ms, doubling for each further one. Errors say which step failed (Failed).
func Run(ctx context.Context, ledger Ledger, a Attempts) (Result, error) {
	for attempt := 1; attempt <= a.Retries+1; attempt++ {
		if ctx.Err() != nil {
			return Result{}, Fail("deadline", ctx.Err())
		}
		if err := a.Check(ctx); err != nil {
			return Result{}, Fail("check", err)
		}
		id, err := ledger.Reserve(a.Scope, attempt, a.Request, a.Estimate)
		if err != nil {
			return Result{}, Fail("reserve", err)
		}
		result, retry, callErr := a.Call(ctx)
		if err = ledger.Settle(id, result); err != nil {
			return Result{}, Fail("settle", err)
		}
		if callErr == nil {
			if ctx.Err() != nil {
				return Result{}, Fail("deadline", ctx.Err())
			}
			if err = a.Check(ctx); err != nil {
				return Result{}, Fail("check", err)
			}
			if ctx.Err() != nil {
				return Result{}, Fail("deadline", ctx.Err())
			}
			return result, nil
		}
		if !retry || attempt > a.Retries {
			return Result{}, Fail("provider", callErr)
		}
		timer := time.NewTimer(time.Duration(250*(1<<(attempt-1))) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Result{}, Fail("deadline", ctx.Err())
		case <-timer.C:
		}
	}
	return Result{}, Fail("provider", ErrUnavailable)
}

// Failure says where a decision failed, for a caller's log: the step, and the
// provider's HTTP status when it answered with one. It holds no request or
// answer content.
type Failure struct {
	// Step is scope, prepare, queue, check, reserve, provider, settle or deadline.
	Step   string `json:"step"`
	Status int    `json:"status,omitempty"`
}

// failed wraps an error with its Failure. Its text and errors.Is behave as the
// error it wraps, so callers that show or match the error see no difference.
type failed struct {
	Failure
	err error
}

func (f *failed) Error() string { return f.err.Error() }
func (f *failed) Unwrap() error { return f.err }

// Fail wraps err with the step that failed and, when err holds a
// StatusError, the provider's status.
func Fail(step string, err error) error {
	f := &failed{Failure: Failure{Step: step}, err: err}
	var status *StatusError
	if errors.As(err, &status) {
		f.Status = status.Code
	}
	return f
}

// Failed reports where an error returned by Run or wrapped by Fail arose; ok
// is false for any other error.
func Failed(err error) (Failure, bool) {
	var f *failed
	if errors.As(err, &f) {
		return f.Failure, true
	}
	return Failure{}, false
}

// StatusError is a provider's non-success HTTP response. Its text is the
// error it wraps; the response body is never kept.
type StatusError struct {
	Code int
	Err  error
}

func (p *StatusError) Error() string { return p.Err.Error() }
func (p *StatusError) Unwrap() error { return p.Err }
