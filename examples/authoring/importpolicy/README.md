# Authoring a Buildcheck analyzer

The analyzer enforces one workspace's forbidden Go import. It uses
[Buildcheck's analyzer Point](../../buildcheck/contracts.go), so the Frame Host
still owns installation, preparation and selection. The analyzer owns parsing,
configuration and diagnostics. The source editor owns source revisions.

[The author exercise](policy_test.go) installs the compiled policy, activates
its declared export, and runs Buildcheck on real Go imports. A malformed import
header causes the required analyzer to fail. The exercise then updates the
configuration against the original installation record, waits for its exact
retirement, and runs the check with the replacement policy.

The policy uses immutable configuration and receives the source revision on
each call. Two application scopes can borrow the same instance. Fencing one
scope retires its Use while the other keeps its own borrow. Two installations
reuse the same release with different forbidden imports and independent
instances. An application that routes users to distinct policies selects the
exact installation in its binding. The scope grant authorizes that binding.
Native instances share the process and its OS privileges.

From an unpacked module artifact, copy `policy.go` and `policy_test.go` into
your new Go module. Require the same version of `github.com/Tangerg/frame`
and run `GOWORK=off go test -mod=mod .`. The
[independent consumer](../../../scripts/go-consumer.py) runs this exact recipe
from the installed module source.
