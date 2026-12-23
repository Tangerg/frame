# Import policy

This plugin adds an analyzer to the [build check](../../buildcheck/README.md). It
reports a Go import that its configuration forbids. Install it twice to forbid two
imports.

[policy.go](policy.go) contains the plugin and [policy_test.go](policy_test.go)
installs it in the build check. To start an analyzer of your own, copy both to a new
module:

```sh
mkdir ../importpolicy
cp examples/authoring/importpolicy/*.go ../importpolicy
cd ../importpolicy
go mod init example.org/importpolicy
go get github.com/Tangerg/frame@latest
go mod tidy
go test .
```
