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

func (r LaunchRequest) Validate() error {
	if err := r.AttemptRef.Validate(); err != nil {
		return err
	}
	if !filepath.IsAbs(r.Command) || !validProgramText(r.Command) {
		return fmt.Errorf("%w: the command %q must be an absolute path in UTF-8 without NUL", frame.ErrInvalid, r.Command)
	}
	if r.ExecutableDigest.Validate() != nil || r.Configuration.Validate() != nil {
		return fmt.Errorf("%w: a process needs the digests of its executable and its configuration", frame.ErrInvalid)
	}
	if r.Directory != "" && (!filepath.IsAbs(r.Directory) || !validProgramText(r.Directory)) {
		return fmt.Errorf("%w: the working directory %q must be an absolute path in UTF-8 without NUL", frame.ErrInvalid, r.Directory)
	}
	if r.CredentialRevision != "" {
		if err := frame.ValidateName("credential revision", r.CredentialRevision); err != nil {
			return err
		}
	}
	for _, argument := range r.Args {
		if !validProgramText(argument) {
			return fmt.Errorf("%w: the arguments of a process must be UTF-8 without NUL", frame.ErrInvalid)
		}
	}
	return validateEnvironment(r.Env)
}

func validateEnvironment(entries []string) error {
	names := make(map[string]bool, len(entries))
	for _, entry := range entries {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			return fmt.Errorf("%w: an environment entry must have the form NAME=value", frame.ErrInvalid)
		}
		key := environmentKey(name)
		if names[key] || !validProgramText(entry) {
			return fmt.Errorf("%w: the environment variable %q must be unique, and UTF-8 without NUL", frame.ErrInvalid, name)
		}
		names[key] = true
	}
	return requirePlatformEnvironment(names)
}

func validProgramText(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsRune(text, '\x00')
}

func (r LaunchRequest) durableIdentity() (framevalue.Digest, error) {
	r.Env = nil
	data, err := json.Marshal(r)
	if err != nil {
		return framevalue.Digest{}, err
	}
	return framevalue.Hash(data), nil
}
