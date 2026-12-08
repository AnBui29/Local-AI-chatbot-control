package hooks

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"botcontrolplane/internal/features"
)

func binding(id, policy string) features.PlanBinding {
	return features.PlanBinding{BindingID: id, Code: id, Runtime: "go", Hook: "inbound.pre_ai",
		TimeoutMS: 50, FailurePolicy: policy}
}

func TestRunnerPreservesPlanOrderAndStopsOnStopPolicy(t *testing.T) {
	runner := NewRunner()
	var order []string
	plan := []features.PlanBinding{binding("a", "continue"), binding("b", "stop"), binding("c", "continue")}
	outcomes, err := runner.Run(context.Background(), plan, func(ctx context.Context, b features.PlanBinding) (any, error) {
		order = append(order, b.BindingID)
		if b.BindingID == "b" {
			return nil, errors.New("boom")
		}
		return b.BindingID, nil
	})
	if err == nil {
		t.Fatal("stop policy did not stop the plan")
	}
	var runErr *RunError
	if !errors.As(err, &runErr) || runErr.BindingID != "b" {
		t.Fatalf("run error = %#v", err)
	}
	if strings.Join(order, ",") != "a,b" {
		t.Fatalf("order = %v", order)
	}
	if len(outcomes) != 2 || outcomes[0].Status != "succeeded" || outcomes[1].Status != "failed" {
		t.Fatalf("outcomes = %#v", outcomes)
	}
}

func TestRunnerContinuesAfterFailureAndRecoversPanic(t *testing.T) {
	runner := NewRunner()
	plan := []features.PlanBinding{binding("a", "continue"), binding("b", "continue"), binding("c", "continue")}
	outcomes, err := runner.Run(context.Background(), plan, func(ctx context.Context, b features.PlanBinding) (any, error) {
		switch b.BindingID {
		case "a":
			return nil, errors.New("soft")
		case "b":
			panic("kaboom")
		default:
			return "ok", nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(outcomes) != 3 || outcomes[2].Status != "succeeded" || !strings.Contains(outcomes[1].Error, "panic") {
		t.Fatalf("outcomes = %#v", outcomes)
	}
}

func TestRunCodeSelectsOnlyTheManifestBinding(t *testing.T) {
	manifests := []features.Manifest{
		{
			Code: "a", APIVersion: 1, ConfigVersion: 1,
			Bindings: []features.BindingSpec{
				{ID: "a.timer", Runtime: "go", Hook: "timer.tick", Priority: 10, TimeoutMS: 100, FailurePolicy: "continue"},
			},
		},
		{
			Code: "b", APIVersion: 1, ConfigVersion: 1,
			Bindings: []features.BindingSpec{
				{ID: "b.timer", Runtime: "go", Hook: "timer.tick", Priority: 20, TimeoutMS: 100, FailurePolicy: "continue"},
			},
		},
	}
	runner := NewRunner()
	var ran []string
	_, err := runner.RunCode(context.Background(), manifests, "timer.tick", "b",
		func(_ context.Context, binding features.PlanBinding) (any, error) {
			ran = append(ran, binding.BindingID)
			return nil, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || ran[0] != "b.timer" {
		t.Fatalf("ran = %v, want [b.timer]", ran)
	}
}

func TestRunCodeFailsWhenManifestExistButBindingIsMissing(t *testing.T) {
	manifests := []features.Manifest{{
		Code: "a", APIVersion: 1, ConfigVersion: 1,
		Bindings: []features.BindingSpec{
			{ID: "a.timer", Runtime: "go", Hook: "timer.tick", Priority: 10, TimeoutMS: 100, FailurePolicy: "continue"},
		},
	}}
	called := false
	_, err := NewRunner().RunCode(context.Background(), manifests, "timer.tick", "missing",
		func(context.Context, features.PlanBinding) (any, error) {
			called = true
			return nil, nil
		})
	if err == nil || called {
		t.Fatalf("missing binding called=%v err=%v", called, err)
	}
}

func TestRunCodeFallsBackWithoutManifests(t *testing.T) {
	var called bool
	_, err := (*Runner)(nil).RunCode(context.Background(), nil, "timer.tick", "demo",
		func(context.Context, features.PlanBinding) (any, error) {
			called = true
			return nil, nil
		})
	if err != nil || !called {
		t.Fatalf("fallback called=%v err=%v", called, err)
	}
}

func TestRunnerHonorsBindingTimeout(t *testing.T) {
	runner := NewRunner()
	plan := []features.PlanBinding{binding("slow", "continue"), binding("fast", "continue")}
	outcomes, err := runner.Run(context.Background(), plan, func(ctx context.Context, b features.PlanBinding) (any, error) {
		if b.BindingID == "slow" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return "ok", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[0].Status != "failed" || outcomes[1].Status != "succeeded" {
		t.Fatalf("outcomes = %#v", outcomes)
	}
}

func TestRunnerCircuitOpensAndCoolsDown(t *testing.T) {
	runner := NewRunner()
	now := time.Now().UTC()
	runner.now = func() time.Time { return now }
	plan := []features.PlanBinding{binding("flaky", "continue")}
	calls := 0
	for attempt := 0; attempt < CircuitAfter; attempt++ {
		if _, err := runner.Run(context.Background(), plan, func(ctx context.Context, b features.PlanBinding) (any, error) {
			calls++
			return nil, errors.New("down")
		}); err != nil {
			t.Fatal(err)
		}
	}
	outcomes, err := runner.Run(context.Background(), plan, func(ctx context.Context, b features.PlanBinding) (any, error) {
		calls++
		return "ok", nil
	})
	if err != nil || outcomes[0].Status != "skipped" || outcomes[0].Error != "circuit_open" {
		t.Fatalf("open circuit = %#v/%v", outcomes, err)
	}
	if calls != CircuitAfter {
		t.Fatalf("executor calls = %d", calls)
	}
	now = now.Add(CircuitCool + time.Second)
	outcomes, err = runner.Run(context.Background(), plan, func(ctx context.Context, b features.PlanBinding) (any, error) {
		calls++
		return "ok", nil
	})
	if err != nil || outcomes[0].Status != "succeeded" || calls != CircuitAfter+1 {
		t.Fatalf("closed circuit = %#v/%v calls=%d", outcomes, err, calls)
	}
}
