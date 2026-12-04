package host_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/synctest"

	"github.com/Tangerg/frame/sdk/go"
	framehost "github.com/Tangerg/frame/sdk/go/host"
	"github.com/Tangerg/frame/sdk/go/value"
)

func TestNativeReleaseKeepsOneOriginalDefinition(t *testing.T) {
	store := newRestorationStore()
	h := testHost(t, framehost.Config{Authority: installationAuthority(store)})
	contract, err := framehost.NewContract[string]("native.definition", "1")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Register(contract); err != nil {
		t.Fatal(err)
	}
	release := value.Hash([]byte("native-definition"))
	define := func(result string) *framehost.Plugin {
		t.Helper()
		plugin, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "read", Contract: contract.Ref()}}},
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				return []framehost.ExportValue{framehost.Export("read", contract).Value(result)}, nil
			},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return plugin
	}
	original, replacement := define("original"), define("replacement")
	alias := *original
	first, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "first", Plugin: original, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	second, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "second", Plugin: &alias, Enabled: true})
	if err != nil {
		t.Fatalf("another installation could not reuse the original definition: %v", err)
	}
	if _, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "third", Plugin: replacement}); !errors.Is(err, frame.ErrContractMismatch) {
		t.Errorf("another implementation claimed the original release: %v", err)
	}
	if _, err := h.Update(t.Context(), first, framehost.InstallationConfig{ID: first.ID, Plugin: replacement, Enabled: true}); !errors.Is(err, frame.ErrContractMismatch) {
		t.Errorf("an update accepted a different definition as a no-op: %v", err)
	}
	store.setRecords(first, second)
	if err := h.Restore(t.Context(), []*framehost.Plugin{original, replacement}); !errors.Is(err, frame.ErrContractMismatch) {
		t.Errorf("restoration selected between two definitions of one release: %v", err)
	}
	if err := h.Restore(t.Context(), []*framehost.Plugin{replacement}); !errors.Is(err, frame.ErrContractMismatch) {
		t.Errorf("restoration replaced the original code under the same release: %v", err)
	}
	if err := h.Restore(t.Context(), []*framehost.Plugin{original, &alias}); err != nil {
		t.Fatalf("restoration refused copies of the original definition: %v", err)
	}
}

func TestRetiringInstanceRetainsItsReleaseDefinition(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := testHost(t, framehost.Config{})
		release := value.Hash([]byte("native-worker"))
		declaration := framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}
		var resource frame.ResourceHandle
		original, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: declaration,
			Setup: func(_ context.Context, setup framehost.Setup) ([]framehost.ExportValue, error) {
				var err error
				resource, err = setup.Own(frame.Resource{Name: "worker", Close: func(context.Context) (frame.ReleaseState, error) {
					return frame.ResourceUnconfirmed, nil
				}})
				return nil, err
			},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		replacement, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: declaration,
			Setup:       func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) { return nil, nil },
		}}})
		if err != nil {
			t.Fatal(err)
		}
		record, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "original", Plugin: original, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		grant, err := h.Admission().OpenScope(t.Context(), "worker-owner")
		if err != nil {
			t.Fatal(err)
		}
		running, err := h.StartUnit(t.Context(), grant, record.Unit(declaration.ID))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := resource.ConfirmReleased(nil); err != nil {
				t.Error(err)
			}
			if err := h.WaitInstanceRetired(t.Context(), running.ID()); err != nil {
				t.Error(err)
			}
		}()
		if err := h.Uninstall(t.Context(), record.ID); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if _, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "replacement", Plugin: replacement}); !errors.Is(err, frame.ErrContractMismatch) {
			t.Errorf("another definition claimed a release still in use: %v", err)
		}
		if _, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "reinstalled", Plugin: original}); err != nil {
			t.Errorf("the original definition could not be reinstalled: %v", err)
		}
	})
}

func TestDeclaredPlanCannotActivateReplacementNativeCode(t *testing.T) {
	h := testHost(t, framehost.Config{})
	release := value.Hash([]byte("native-plan"))
	unit := framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo}
	define := func(calls *int) *framehost.Plugin {
		t.Helper()
		plugin, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: unit,
			Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
				(*calls)++
				return nil, nil
			},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return plugin
	}
	var original, replacement int
	config := framehost.InstallationConfig{ID: "worker", Plugin: define(&original), Enabled: true}
	record, err := h.Install(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	root := record.Unit(unit.ID)
	plan, err := h.PlanUnit(t.Context(), "", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Uninstall(t.Context(), config.ID); err != nil {
		t.Fatal(err)
	}
	config.Plugin = define(&replacement)
	if _, err := h.Install(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ActivatePlan(t.Context(), "", plan); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("retained plan admitted another definition: %v", err)
	}
	if original != 0 || replacement != 0 {
		t.Fatal("stale plan entered author code")
	}
	if _, err := h.ActivateUnit(t.Context(), "", root); err != nil || replacement != 1 {
		t.Fatalf("current declaration activation: calls=%d, error=%v", replacement, err)
	}
}

type planDriver struct {
	profile      framehost.Profile
	preparations int
}

func (d *planDriver) Profile() framehost.Profile { return d.profile }

func (d *planDriver) Prepare(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
	d.preparations++
	return nil, nil
}

func TestDeclaredPlanCannotActivateReplacementDriver(t *testing.T) {
	first := &planDriver{profile: framehost.LocalProcess}
	replacement := &planDriver{profile: framehost.StaticResource}
	h := testHost(t, framehost.Config{Drivers: []framehost.Driver{first, replacement}})
	release := value.Hash([]byte("driver-plan"))
	const unitID framehost.UnitID = "main"
	install := func(profile framehost.Profile) framehost.InstallationRecord {
		t.Helper()
		plugin, err := framehost.Define(framehost.Definition{Revision: release, Units: []framehost.Unit{{
			Declaration: framehost.UnitDeclaration{ID: unitID, Profile: profile},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		record, err := h.Install(t.Context(), framehost.InstallationConfig{ID: "worker", Plugin: plugin, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	original := install(first.Profile())
	root := original.Unit(unitID)
	plan, err := h.PlanUnit(t.Context(), "", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Uninstall(t.Context(), original.ID); err != nil {
		t.Fatal(err)
	}
	install(replacement.Profile())
	if err := h.Admission().Admit(t.Context(), func(ctx context.Context) error {
		_, err := h.ValidatePlanUnder(ctx, plan)
		return err
	}); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Errorf("retained plan could authorize a business record: %v", err)
	}
	if _, err := h.ActivatePlan(t.Context(), "", plan); !errors.Is(err, framehost.ErrStaleBinding) {
		t.Fatalf("retained plan reached another driver: %v", err)
	}
	if first.preparations != 0 || replacement.preparations != 0 {
		t.Fatal("stale plan entered driver preparation")
	}
	if _, err := h.ActivateUnit(t.Context(), "", root); err != nil || replacement.preparations != 1 {
		t.Fatalf("current driver activation: calls=%d, error=%v", replacement.preparations, err)
	}
}

func TestInstallationRetainsItsCapturedPlugin(t *testing.T) {
	for _, operation := range []string{"install", "update", "replace", "restore"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			store := newRestorationStore()
			host, err := framehost.New(ctx, framehost.Config{Authority: installationAuthority(store)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if outcome, err := host.Close(context.Background()); err != nil || !outcome.Released {
					t.Errorf("host close: %+v, %v", outcome, err)
				}
			})
			contract, err := framehost.NewContract[string]("captured.plugin", "1")
			if err != nil {
				t.Fatal(err)
			}
			if err := host.Register(contract); err != nil {
				t.Fatal(err)
			}
			define := func(revision, result string) *framehost.Plugin {
				t.Helper()
				plugin, err := framehost.Define(framehost.Definition{Revision: value.Hash([]byte(revision)), Units: []framehost.Unit{{
					Declaration: framehost.UnitDeclaration{ID: "main", Profile: framehost.NativeGo, Exports: []framehost.ExportDeclaration{{Name: "result", Contract: contract.Ref()}}},
					Setup: func(context.Context, framehost.Setup) ([]framehost.ExportValue, error) {
						return []framehost.ExportValue{framehost.Export("result", contract).Value(result)}, nil
					},
				}}})
				if err != nil {
					t.Fatal(err)
				}
				return plugin
			}
			original := define("original-release", "original implementation")
			expected := framehost.InstallationRecord{ID: "captured", Release: original.Revision(), Enabled: true}
			config := framehost.InstallationConfig{ID: expected.ID, Plugin: original, Enabled: true}
			switch operation {
			case "install":
				_, err = host.Install(ctx, config)
			case "update", "replace":
				var previous framehost.InstallationRecord
				previous, err = host.Install(ctx, framehost.InstallationConfig{ID: expected.ID, Plugin: define("previous-release", "previous implementation"), Enabled: true})
				if err == nil {
					if operation == "update" {
						_, err = host.Update(ctx, previous, config)
					} else {
						err = host.Replace(ctx, expected.ID, original, nil)
					}
				}
			case "restore":
				store.setRecords(expected)
				err = host.Restore(ctx, []*framehost.Plugin{original})
			}
			if err != nil {
				t.Fatal(err)
			}
			*original = *define("replacement-release", "replacement implementation")
			record, exists := host.Installation(expected.ID)
			if !exists || !reflect.DeepEqual(record, expected) {
				t.Fatalf("captured record changed: %+v", record)
			}
			source := framehost.ExportRef{InstallationID: record.ID, Release: record.Release, UnitID: "main", Export: "result", Contract: contract.Ref()}
			plan, err := host.Plan(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			scope, err := host.Admission().OpenScope(ctx, "capture.consumer")
			if err != nil {
				t.Fatal(err)
			}
			if err := host.WithUse(ctx, scope, plan, func(use framehost.Use) error {
				return framehost.BorrowExport(ctx, use, source, func(_ context.Context, got string) error {
					if got != "original implementation" {
						t.Errorf("captured release executed %q", got)
					}
					return nil
				})
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
