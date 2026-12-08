// Package hooks is the single execution path for plugin bindings. It owns
// ordering (the caller passes a features.ExecutionPlan), per-binding timeout,
// panic recovery, failure policy and the per-binding circuit. It deliberately
// does no rendering and no SQLite write itself.
package hooks

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"botcontrolplane/internal/features"
)

const (
	DefaultTimeout = 2 * time.Second
	CircuitAfter   = 3
	CircuitCool    = 30 * time.Second
)

type Outcome struct {
	BindingID  string `json:"binding_id"`
	Code       string `json:"code"`
	Runtime    string `json:"runtime"`
	Status     string `json:"status"`
	Result     any    `json:"result,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
}

type RunError struct {
	BindingID string
	Err       error
	Retry     bool
}

func (e *RunError) Error() string {
	return fmt.Sprintf("hook %s failed: %v", e.BindingID, e.Err)
}

func (e *RunError) Unwrap() error { return e.Err }

type Executor func(ctx context.Context, binding features.PlanBinding) (any, error)

type circuitState struct {
	failures  int
	openUntil time.Time
}

type Runner struct {
	mu       sync.Mutex
	circuits map[string]*circuitState
	now      func() time.Time
}

func NewRunner() *Runner {
	return &Runner{circuits: map[string]*circuitState{}, now: func() time.Time { return time.Now().UTC() }}
}

// RunCode executes one binding selected from the manifest plan for “hook“.
// It is the migration adapter for call sites that still own a single plugin
// decision: the binding (timeout/failure/circuit) comes from the contract, not
// from an inline if-chain. A nil runner or a checkout without manifests falls
// back to the direct call so tests and first boot keep working.
func (r *Runner) RunCode(ctx context.Context, manifests []features.Manifest, hook, code string,
	exec Executor) ([]Outcome, error) {
	if r == nil || len(manifests) == 0 {
		_, err := exec(ctx, features.PlanBinding{})
		return nil, err
	}
	plan := features.ExecutionPlan(manifests, hook)
	filtered := make([]features.PlanBinding, 0, 1)
	for _, binding := range plan {
		if binding.Code == code && binding.Runtime == "go" {
			filtered = append(filtered, binding)
		}
	}
	if len(filtered) == 0 {
		return nil, fmt.Errorf("binding %s/%s missing from manifest plan", hook, code)
	}
	return r.Run(ctx, filtered, exec)
}

// Run executes the plan in the exact order supplied. It never holds a lock
// while executing a binding, and one panic cannot kill the worker.
func (r *Runner) Run(ctx context.Context, plan []features.PlanBinding, exec Executor) ([]Outcome, error) {
	outcomes := make([]Outcome, 0, len(plan))
	for _, binding := range plan {
		if err := ctx.Err(); err != nil {
			return outcomes, err
		}
		if r.open(binding.BindingID) {
			outcomes = append(outcomes, Outcome{
				BindingID: binding.BindingID, Code: binding.Code, Runtime: binding.Runtime,
				Status: "skipped", Error: "circuit_open",
			})
			continue
		}
		timeout := time.Duration(binding.TimeoutMS) * time.Millisecond
		if timeout <= 0 {
			timeout = DefaultTimeout
		}
		budget := timeout
		if deadline, ok := ctx.Deadline(); ok {
			remaining := time.Until(deadline)
			if remaining < budget {
				budget = remaining
			}
		}
		if budget <= 0 {
			return outcomes, context.DeadlineExceeded
		}
		callCtx, cancel := context.WithTimeout(ctx, budget)
		started := r.now()
		result, err := call(callCtx, exec, binding)
		cancel()
		outcome := Outcome{
			BindingID: binding.BindingID, Code: binding.Code, Runtime: binding.Runtime,
			Result: result, DurationMS: r.now().Sub(started).Milliseconds(),
		}
		if err != nil {
			r.fail(binding.BindingID)
			outcome.Status = "failed"
			outcome.Error = err.Error()
			outcomes = append(outcomes, outcome)
			switch binding.FailurePolicy {
			case "continue":
				continue
			default:
				return outcomes, &RunError{BindingID: binding.BindingID, Err: err,
					Retry: binding.FailurePolicy == "retry"}
			}
		}
		r.success(binding.BindingID)
		outcome.Status = "succeeded"
		outcomes = append(outcomes, outcome)
	}
	return outcomes, nil
}

func call(ctx context.Context, exec Executor, binding features.PlanBinding) (result any, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panic: %v", recovered)
		}
	}()
	if exec == nil {
		return nil, errors.New("nil executor")
	}
	return exec(ctx, binding)
}

func (r *Runner) open(bindingID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.circuits[bindingID]
	if state == nil || state.openUntil.IsZero() {
		return false
	}
	if r.now().After(state.openUntil) {
		delete(r.circuits, bindingID)
		return false
	}
	return true
}

func (r *Runner) fail(bindingID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.circuits[bindingID]
	if state == nil {
		state = &circuitState{}
		r.circuits[bindingID] = state
	}
	state.failures++
	if state.failures >= CircuitAfter {
		state.openUntil = r.now().Add(CircuitCool)
	}
}

func (r *Runner) success(bindingID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.circuits, bindingID)
}

// CircuitOpen reports the current circuit state for health/metrics.
func (r *Runner) CircuitOpen(bindingID string) bool {
	return r.open(bindingID)
}
