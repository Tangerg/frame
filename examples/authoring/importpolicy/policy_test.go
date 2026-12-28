package importpolicy

import (
	"context"
	"errors"
	"go/scanner"
	"slices"
	"testing"

	"github.com/Tangerg/frame/examples/buildcheck"
	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

const sourceWithFormat = "package example\nimport \"fmt\"\n"

func TestBuildcheckAuthorUpdatesPolicyAfterARealCheck(t *testing.T) {
	ctx := t.Context()
	engine := newEngine(t, sourceWithFormat)
	plugin, err := Define(engine.Contracts().Analyzers)
	noError(t, err)
	original := installPolicy(t, engine, "workspace-policy", plugin, Policy{ForbiddenImport: "fmt"})
	result, err := engine.Run(ctx)
	if err != nil || len(result.Diagnostics) != 1 || result.Diagnostics[0].Analyzer != analyzerName || result.Diagnostics[0].Line != 2 {
		t.Fatalf("the authored check did not report the forbidden import: %+v, %v", result, err)
	}
	engine.Source().Replace("package")
	if _, err := engine.Run(ctx); !errors.As(err, new(scanner.ErrorList)) {
		t.Fatalf("the required analyzer hid invalid Go input: %v", err)
	}

	next := policyInstallation(t, original.ID, plugin, Policy{ForbiddenImport: "os"})
	retiring, err := engine.Host().Update(ctx, original, next)
	if err != nil || len(retiring) != 1 {
		t.Fatalf("update lost the original analyzer retirement: %v, %v", retiring, err)
	}
	noError(t, engine.Host().WaitInstanceRetired(ctx, retiring[0]))
	activatePolicy(t, engine, original)
	engine.Source().Replace(sourceWithFormat)
	if result, err := engine.Run(ctx); err != nil || len(result.Diagnostics) != 0 {
		t.Fatalf("the new installation retained the old policy: %+v, %v", result, err)
	}
	engine.Source().Replace("package example\nimport \"os\"\n")
	if result, err := engine.Run(ctx); err != nil || len(result.Diagnostics) != 1 || result.Diagnostics[0].Analyzer != analyzerName {
		t.Fatalf("the new policy did not run: %+v, %v", result, err)
	}
}

func TestScopesShareAnAnalyzerAndInstallationsKeepSeparatePolicies(t *testing.T) {
	ctx := t.Context()
	engine := newEngine(t, sourceWithFormat)
	plugin, err := Define(engine.Contracts().Analyzers)
	noError(t, err)
	strict := installPolicy(t, engine, "shared-policy", plugin, Policy{ForbiddenImport: "fmt"})
	relaxed := installPolicy(t, engine, "independent-policy", plugin, Policy{ForbiddenImport: "os"})
	if strict.Release != relaxed.Release {
		t.Fatal("installation settings changed the author release")
	}
	const frontendScope framehost.ScopeID = "workspace:frontend"
	frontend, err := engine.Host().Admission().OpenScope(ctx, frontendScope)
	noError(t, err)
	backend, err := engine.Host().Admission().OpenScope(ctx, "workspace:backend")
	noError(t, err)
	owner := frame.NewLifetime(ctx)
	t.Cleanup(func() {
		if _, err := owner.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	acquire := func(installation framehost.InstallationRecord, scope framehost.ScopeGrant) framehost.Use {
		t.Helper()
		plan, err := engine.Host().Plan(ctx, framehost.PlanRequest{Roots: []frame.ExportRef{policyExport(engine, installation)}})
		noError(t, err)
		use, err := engine.Host().Acquire(ctx, plan, framehost.UseConfig{Owner: owner, Scope: scope})
		noError(t, err)
		return use
	}
	first := acquire(strict, frontend)
	shared := acquire(strict, backend)
	independent := acquire(relaxed, backend)
	var strictID, relaxedID string
	for _, instance := range engine.Host().Observations() {
		switch instance.Source.InstallationID {
		case strict.ID:
			if strictID != "" || len(instance.Uses) != 2 || !slices.Contains(instance.Uses, first.ID()) || !slices.Contains(instance.Uses, shared.ID()) {
				t.Fatalf("two scopes did not share one analyzer: %+v", instance)
			}
			strictID = instance.ID
		case relaxed.ID:
			if relaxedID != "" || !slices.Equal(instance.Uses, []string{independent.ID()}) {
				t.Fatalf("independent configuration borrowed the wrong analyzer: %+v", instance)
			}
			relaxedID = instance.ID
		}
	}
	if strictID == "" || relaxedID == "" || strictID == relaxedID {
		t.Fatal("the two installations did not establish separate instances")
	}

	check := func(use framehost.Use, installation framehost.InstallationRecord, want int) {
		t.Helper()
		err := framehost.BorrowExport(ctx, use, policyExport(engine, installation), func(ctx context.Context, analyzer buildcheck.Analyzer) error {
			diagnostics, err := analyzer(ctx, engine.Source().Read())
			if err == nil && len(diagnostics) != want {
				t.Errorf("wrong diagnostics for %s: %+v", installation.ID, diagnostics)
			}
			return err
		})
		noError(t, err)
	}
	check(first, strict, 1)
	check(shared, strict, 1)
	check(independent, relaxed, 0)

	engine.Host().Admission().FenceScope(frontendScope)
	_, err = first.WaitRetired(ctx)
	noError(t, err)
	check(shared, strict, 1)
	_, err = shared.Close(ctx)
	noError(t, err)
	noError(t, engine.Host().Uninstall(ctx, strict.ID, nil))
	noError(t, engine.Host().WaitInstanceRetired(ctx, strictID))
	check(independent, relaxed, 0)
}

func newEngine(t *testing.T, input string) buildcheck.Engine {
	t.Helper()
	engine, err := buildcheck.New(t.Context(), buildcheck.NewSource(input))
	noError(t, err)
	t.Cleanup(func() {
		if err := engine.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return engine
}

func installPolicy(t *testing.T, engine buildcheck.Engine, id frame.InstallationID, plugin *frame.Plugin, policy Policy) framehost.InstallationRecord {
	t.Helper()
	installation, err := engine.Host().Install(t.Context(), policyInstallation(t, id, plugin, policy))
	noError(t, err)
	activatePolicy(t, engine, installation)
	return installation
}

func activatePolicy(t *testing.T, engine buildcheck.Engine, installation framehost.InstallationRecord) {
	t.Helper()
	plan, err := engine.Host().Plan(t.Context(), framehost.PlanRequest{Roots: []frame.ExportRef{policyExport(engine, installation)}})
	noError(t, err)
	_, err = engine.Host().Activate(t.Context(), plan)
	noError(t, err)
}

func policyInstallation(t *testing.T, id frame.InstallationID, plugin *frame.Plugin, policy Policy) framehost.InstallationConfig {
	t.Helper()
	configuration, err := framevalue.EncodeJSON(policy)
	noError(t, err)
	return framehost.InstallationConfig{ID: id, Plugin: plugin, Configuration: configuration.Bytes(), Enabled: true}
}

func policyExport(engine buildcheck.Engine, installation framehost.InstallationRecord) frame.ExportRef {
	return installation.Unit(analyzerName).Export(analyzerName, engine.Contracts().Analyzers.Ref())
}

func noError(t *testing.T, err error) {
	if err != nil {
		t.Helper()
		t.Fatal(err)
	}
}
