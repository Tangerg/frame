# Authoring a Buildcheck analyzer

The analyzer enforces one workspace's forbidden Go import. It uses
[Buildcheck's analyzer Point](../../buildcheck/contracts.go), so the Frame Host
still owns installation, preparation and selection. The analyzer owns parsing,
configuration and diagnostics. The source editor owns source revisions.

The policy uses immutable configuration and receives the source revision on
each call. Two installations can reuse the same release with different forbidden
imports; an application that routes users to distinct policies selects the
exact installation in its binding.

To author your own, copy `policy.go` and `policy_test.go` into a new Go module,
require the same version of `github.com/Tangerg/frame` and run
`GOWORK=off go test -mod=mod .`. The
[independent consumer](../../../scripts/go-consumer.mjs) runs this exact recipe
from the installed module source.
