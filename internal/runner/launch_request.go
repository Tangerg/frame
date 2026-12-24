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
	if err := request.AttemptRef.Validate(); err != nil {
		return err
	}
	if !filepath.IsAbs(request.Command) || !validProgramText(request.Command) {
		return fmt.Errorf("%w: the command %q must be an absolute path in UTF-8 without NUL", frame.ErrInvalid, request.Command)
	}
	if request.ExecutableDigest.Validate() != nil || request.Configuration.Validate() != nil {
		return fmt.Errorf("%w: a process needs the digests of its executable and its configuration", frame.ErrInvalid)
	}
	if request.Directory != "" && (!filepath.IsAbs(request.Directory) || !validProgramText(request.Directory)) {
		return fmt.Errorf("%w: the working directory %q must be an absolute path in UTF-8 without NUL", frame.ErrInvalid, request.Directory)
	}
	if request.CredentialRevision != "" {
		if err := frame.ValidateName("credential revision", request.CredentialRevision); err != nil {
			return err
		}
	}
	for _, argument := range request.Args {
		if !validProgramText(argument) {
			return fmt.Errorf("%w: the arguments of a process must be UTF-8 without NUL", frame.ErrInvalid)
		}
	}
	return validateEnvironment(request.Env)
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

func (request LaunchRequest) durableIdentity() (framevalue.Digest, error) {
	request.Env = nil
	data, err := json.Marshal(request)
	if err != nil {
		return framevalue.Digest{}, err
	}
	return framevalue.Hash(data), nil
}
