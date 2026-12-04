package native

import (
	"embed"
	"io/fs"
)

//go:embed plugins.go release.go workflow.go consumer_test.go README.md
var projectFiles embed.FS

func Template() fs.FS { return projectFiles }
