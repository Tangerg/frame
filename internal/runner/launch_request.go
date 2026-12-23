package runner

import (
	json "encoding/json/v2"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

type LaunchRequest struct {
	AttemptRef
	Command            string            `json:"command"`
	ExecutableDigest   framevalue.Digest `json:"executableDigest"`
	Args               []string          `json:"args,omitempty"`
	Env                []string          `json:"env"`
	Directory          string            `json:"directory,omitempty"`
	Configuration      framevalue.Digest `json:"configuration"`
	CredentialRevision string            `json:"credentialRevision,omitempty"`
}

func (request LaunchRequest) Validate() error {
	if request.AttemptRef.Validate() != nil || !filepath.IsAbs(request.Command) || !validProgramText(request.Command) || request.ExecutableDigest.Validate() != nil || request.Configuration.Validate() != nil {
		return fmt.Errorf("%w: runner requires exact launch identity", frame.ErrInvalid)
	}
	if request.Directory != "" && (!filepath.IsAbs(request.Directory) || !validProgramText(request.Directory)) {
		return fmt.Errorf("%w: runner working directory must be absolute utf-8 text without nul", frame.ErrInvalid)
	}
	if request.CredentialRevision != "" && !frame.ValidName(request.CredentialRevision) {
		return fmt.Errorf("%w: runner credential revision", frame.ErrInvalid)
	}
	for _, argument := range request.Args {
		if !validProgramText(argument) {
			return fmt.Errorf("%w: runner arguments must be utf-8 text without nul", frame.ErrInvalid)
		}
	}
	return validateEnvironment(request.Env)
}

// validateEnvironment requires unique names, compared as the platform compares them.
func validateEnvironment(entries []string) error {
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		key, _, ok := strings.Cut(entry, "=")
		key = environmentKey(key)
		if !ok || key == "" || !validProgramText(entry) || names[key] {
			return fmt.Errorf("%w: runner environment requires unique names and utf-8 text without nul", frame.ErrInvalid)
		}
		names[key] = true
	}
	return requirePlatformEnvironment(names)
}

func validProgramText(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsRune(text, '\x00')
}

// durableIdentity excludes credential values. While the child is live, its
// original injected environment is checked directly on replay.
func (request LaunchRequest) durableIdentity() (framevalue.Digest, error) {
	request.Env = nil
	data, err := json.Marshal(request)
	if err != nil {
		return framevalue.Digest{}, err
	}
	return framevalue.Hash(data), nil
}
