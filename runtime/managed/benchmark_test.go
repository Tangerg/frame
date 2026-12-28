package managed_test

import (
	"testing"
	"time"

	"github.com/Tangerg/frame/internal/runner"
	"github.com/Tangerg/frame/internal/testcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/runtime/managed"
	"github.com/Tangerg/frame/sdk/go"
)

func BenchmarkManagedProcessRetirement(b *testing.B) {
	env := newEnvironment(b, false)
	ctx := env.ctx
	owner := frame.NewLifetime(ctx)
	defer owner.Close(ctx)
	scope, err := env.host.Admission().OpenScope(ctx, "benchmark")
	testcheck.NoError(b, err)
	var activation, useDrain, physicalRetirement, settlementRead time.Duration
	b.ReportAllocs()
	for b.Loop() {
		plan, err := env.host.Plan(ctx, exportRoots(env.ref))
		testcheck.NoError(b, err)
		started := time.Now()
		use, err := env.host.Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
		testcheck.NoError(b, err)
		activation += time.Since(started)
		b.StopTimer()
		records, err := env.store.PendingAttempts(ctx)
		if err != nil || len(records) != 1 {
			b.Fatalf("PendingAttempts() = %v, %v; want one original execution record", records, err)
		}
		attemptID := records[0].Attempt.ID
		b.StartTimer()
		testcheck.NoError(b, env.host.Retire(ctx, env.ref.InstallationID))
		started = time.Now()
		if result, err := use.Close(ctx); err != nil || !result.Released {
			b.Fatalf("original Use drain: %+v, %v", result, err)
		}
		useDrain += time.Since(started)
		started = time.Now()
		testcheck.NoError(b, env.host.WaitRetired(ctx, env.ref.InstallationID))
		physicalRetirement += time.Since(started)
		started = time.Now()
		record, err := env.store.Attempt(ctx, attemptID)
		if err != nil || record.State() != framehost.AttemptReleased {
			b.Fatalf("retirement completed without an exit receipt: %+v, %v", record, err)
		}
		proof, err := env.runner.Inspect(ctx, managed.RunnerAttemptForTest(record.Attempt))
		if err != nil || proof.State != runner.Exited || storedExit(b, record).ProofID != proof.ProofID {
			b.Fatalf("settlement lost the original exit: %+v, %v", proof, err)
		}
		settlementRead += time.Since(started)
	}
	for _, metric := range []struct {
		name     string
		duration time.Duration
	}{
		{"activation-ns/op", activation},
		{"use-drain-ns/op", useDrain},
		{"exit-and-settle-ns/op", physicalRetirement},
		{"settlement-read-ns/op", settlementRead},
	} {
		b.ReportMetric(float64(metric.duration)/float64(b.N), metric.name)
	}
}
