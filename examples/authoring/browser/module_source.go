package browserauthor

import (
	"context"
	"io"
	"net/http"

	"github.com/Tangerg/frame/browser"
	"github.com/Tangerg/frame/host"
	"github.com/Tangerg/frame/value"
)

const (
	modulePrefix = "/modules/"
	moduleSuffix = ".mjs"
	releaseParam = "release"
)

// Control replies and HTTP delivery borrow the same capture from the application
// so replacing its Realm advances module availability in one place.
type ModuleSource struct {
	installation host.InstallationID
	current      func() Artifact
}

func NewModuleSource(installation host.InstallationID, current func() Artifact) ModuleSource {
	return ModuleSource{installation: installation, current: current}
}

func (m ModuleSource) Module(_ context.Context, binding host.UnitBinding) (browser.Artifact, error) {
	if binding.Source.InstallationID != m.installation {
		return browser.Artifact{}, host.ErrStaleBinding
	}
	artifact := m.current()
	release := artifact.Release()
	if release.IsZero() || release != binding.Source.Release {
		return browser.Artifact{}, host.ErrStaleBinding
	}
	return browser.Artifact{Path: modulePrefix + moduleName(release), Digest: artifact.moduleDigest}, nil
}

func moduleName(release value.Digest) string { return release.String() + moduleSuffix }

func (m ModuleSource) Mount(mux *http.ServeMux) {
	mux.HandleFunc(http.MethodGet+" "+modulePrefix+"{"+releaseParam+"}", m.serve)
}

func (m ModuleSource) serve(w http.ResponseWriter, r *http.Request) {
	artifact := m.current()
	release := artifact.Release()
	if release.IsZero() || r.PathValue(releaseParam) != moduleName(release) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	_, _ = io.WriteString(w, artifact.module)
}
