package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	json "encoding/json/v2"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Tangerg/frame"
	"github.com/Tangerg/frame/contractgen"
	"github.com/Tangerg/frame/distribution"
	"github.com/Tangerg/frame/internal/boundedio"
	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/value"
)

// boundedFile reports an oversized input with the distribution capacity
// category the CLI's callers branch on.
func boundedFile(path string, limit int64) ([]byte, error) {
	data, err := localfile.ReadRegular(path, limit)
	if errors.Is(err, boundedio.ErrTooLarge) {
		return nil, errors.Join(distribution.ErrCapacity, err)
	}
	return data, err
}

func runPackage(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("frame package", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	source := flags.String("source", "", "release source directory; defaults to manifest directory")
	manifestPath := flags.String("manifest", "", "source manifest")
	destination := flags.String("out", "", "new archive path")
	if err := flags.Parse(args); err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	if flags.NArg() != 0 || *destination == "" || (*source == "" && *manifestPath == "") {
		return fmt.Errorf("%w: provide --manifest or --source, and --out", frame.ErrInvalid)
	}
	if *manifestPath == "" {
		*manifestPath = filepath.Join(*source, distribution.ManifestName)
	}
	if *source == "" {
		*source = filepath.Dir(*manifestPath)
	}
	data, err := boundedFile(*manifestPath, distribution.DefaultLimits().MaxManifestBytes)
	if err != nil {
		return err
	}
	var manifest distribution.Manifest
	if err = json.Unmarshal(data, &manifest, json.RejectUnknownMembers(true)); err != nil {
		return errors.Join(distribution.ErrInvalid, err)
	}
	temp, err := os.CreateTemp(filepath.Dir(*destination), ".frame-package-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	hash := sha256.New()
	release, err := distribution.Build(context.Background(), *source, manifest, io.MultiWriter(temp, hash))
	if err == nil {
		err = temp.Sync()
	}
	if err = errors.Join(err, temp.Close()); err != nil {
		return err
	}
	// A reader never sees a partial archive; a concurrent publisher cannot replace the winner.
	if err = os.Link(temp.Name(), *destination); err != nil {
		return err
	}
	return json.MarshalWrite(output, packageReceipt{ArchiveDigest: value.DigestOf([sha256.Size]byte(hash.Sum(nil))), ReleaseDigest: release.Digest, Manifest: release.Manifest})
}

// packageReceipt shares inspection's vocabulary: the archive's bytes, the
// release identity and the manifest that identity covers.
type packageReceipt struct {
	ArchiveDigest value.Digest          `json:"archiveDigest"`
	ReleaseDigest value.Digest          `json:"releaseDigest"`
	Manifest      distribution.Manifest `json:"manifest"`
}

type inspection struct {
	packageReceipt
	Integrity      integrityStatus      `json:"integrity"`
	HostSupport    hostSupportStatus    `json:"hostProfileSupport"`
	HostBinding    hostBindingStatus    `json:"hostBinding"`
	PublisherTrust publisherTrustStatus `json:"publisherTrust"`
	Execution      executionStatus      `json:"execution"`
}

type integrityStatus string
type hostSupportStatus string
type hostBindingStatus string
type publisherTrustStatus string
type executionStatus string
type diagnosticCode string

const (
	integrityVerified      integrityStatus      = "verified"
	hostSupportNotAssessed hostSupportStatus    = "not_assessed"
	hostBindingNotAssessed hostBindingStatus    = "not_assessed"
	publisherNotAssessed   publisherTrustStatus = "not_assessed"
	publisherPinnedArchive publisherTrustStatus = "pinned_archive"
	publisherSignedArchive publisherTrustStatus = "signed_archive"
	executionNotAuthorized executionStatus      = "not_authorized"

	diagnosticUntrusted        diagnosticCode = "untrusted"
	diagnosticIntegrity        diagnosticCode = "integrity"
	diagnosticCapacity         diagnosticCode = "capacity"
	diagnosticNotFound         diagnosticCode = "not_found"
	diagnosticAlreadyExists    diagnosticCode = "already_exists"
	diagnosticContractMismatch diagnosticCode = "contract_mismatch"
	diagnosticInvalidRequest   diagnosticCode = "invalid_request"
	diagnosticOperationFailed  diagnosticCode = "operation_failed"
)

type publisherPolicy struct {
	Archives []value.Digest `json:"allowedArchiveDigests"`
}

func runInspect(args []string, output io.Writer) error {
	options, err := parseArchiveOptions(args, nil)
	if err != nil {
		return err
	}
	return inspectArchive(output, options)
}

func runVerify(args []string, output io.Writer) error {
	options, err := parseArchiveOptions(args, func(flags *flag.FlagSet, options *archiveOptions) {
		flags.StringVar(&options.expected, "digest", "", "expected archive digest")
		flags.StringVar(&options.policy, "policy", "", "publisher policy containing trusted archive digests")
		flags.StringVar(&options.publisherKey, "publisher-key", "", "trusted Ed25519 public key in PEM format")
		flags.StringVar(&options.signature, "signature", "", "detached archive signature")
	})
	if err != nil {
		return err
	}
	if (options.publisherKey == "") != (options.signature == "") {
		return fmt.Errorf("%w: provide --publisher-key and --signature together", frame.ErrInvalid)
	}
	return inspectArchive(output, options)
}

type archiveOptions struct {
	archive      string
	expected     string
	policy       string
	publisherKey string
	signature    string
	format       reportFormat
}

func parseArchiveOptions(args []string, register func(*flag.FlagSet, *archiveOptions)) (archiveOptions, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return archiveOptions{}, fmt.Errorf("%w: provide an archive path followed by options", frame.ErrInvalid)
	}
	options := archiveOptions{archive: args[0]}
	flags := flag.NewFlagSet("archive", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	format := flags.String("format", string(jsonFormat), "report format (json or text)")
	if register != nil {
		register(flags, &options)
	}
	if err := flags.Parse(args[1:]); err != nil {
		return archiveOptions{}, errors.Join(frame.ErrInvalid, err)
	}
	if flags.NArg() != 0 || (*format != string(jsonFormat) && *format != string(textFormat)) {
		return archiveOptions{}, fmt.Errorf("%w: expected --format json or text and no extra arguments", frame.ErrInvalid)
	}
	options.format = reportFormat(*format)
	return options, nil
}

type reportFormat string

const (
	jsonFormat reportFormat = "json"
	textFormat reportFormat = "text"
)

func inspectArchive(output io.Writer, options archiveOptions) error {
	limits := distribution.DefaultLimits()
	var pin *value.Digest
	if options.expected != "" {
		expected, err := value.ParseDigest(options.expected)
		if err != nil {
			return err
		}
		pin = &expected
	}
	verified, err := distribution.VerifyArchive(context.Background(), options.archive, pin, limits)
	if err != nil {
		return err
	}
	result := inspection{
		packageReceipt: packageReceipt{ArchiveDigest: verified.ArchiveDigest, ReleaseDigest: verified.Release.Digest, Manifest: verified.Release.Manifest},
		Integrity:      integrityVerified, PublisherTrust: publisherNotAssessed,
		HostSupport: hostSupportNotAssessed, HostBinding: hostBindingNotAssessed,
		Execution: executionNotAuthorized,
	}
	if options.policy != "" {
		if err := checkPublisherPolicy(options.policy, verified.ArchiveDigest, limits); err != nil {
			return err
		}
		result.PublisherTrust = publisherPinnedArchive
	}
	if options.signature != "" {
		if err := checkPublisherSignature(options, verified.ArchiveDigest, limits); err != nil {
			return err
		}
		result.PublisherTrust = publisherSignedArchive
	}
	return result.write(output, options.format)
}

func checkPublisherSignature(options archiveOptions, digest value.Digest, limits distribution.Limits) error {
	keyFile, err := boundedFile(options.publisherKey, limits.MaxManifestBytes)
	if err != nil {
		return err
	}
	block, remainder := pem.Decode(keyFile)
	if block == nil || block.Type != "PUBLIC KEY" || strings.TrimSpace(string(remainder)) != "" {
		return fmt.Errorf("%w: expected one public key PEM block", frame.ErrInvalid)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	key, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return fmt.Errorf("%w: publisher key must use ed25519", frame.ErrInvalid)
	}
	signature, err := boundedFile(options.signature, ed25519.SignatureSize)
	if err != nil {
		return err
	}
	return distribution.VerifyArchiveSignature(digest, key, signature)
}

func (r inspection) write(output io.Writer, format reportFormat) error {
	if format == jsonFormat {
		return json.MarshalWrite(output, r)
	}
	_, err := fmt.Fprintf(output, `package: %s
version: %s
archive digest: %s
release digest: %s
integrity: %s (archive layout, manifest declarations and artifact bytes)
host profile support: %s (requires the host's drivers and native implementations)
host binding: %s (requires installed candidates and Host planning)
publisher trust: %s
execution: %s (no plugin code was executed)
`,
		r.Manifest.Package, r.Manifest.Version, r.ArchiveDigest, r.ReleaseDigest,
		r.Integrity, r.HostSupport, r.HostBinding, r.PublisherTrust, r.Execution)
	if err != nil {
		return err
	}
	for _, unit := range r.Manifest.Units {
		if _, err := fmt.Fprintf(output, "unit: %s (profile: %s)\n", unit.ID, unit.Profile); err != nil {
			return err
		}
	}
	return nil
}

func checkPublisherPolicy(path string, digest value.Digest, limits distribution.Limits) error {
	data, err := boundedFile(path, limits.MaxManifestBytes)
	if err != nil {
		return err
	}
	var policy publisherPolicy
	if err = value.DecodeValue(data, &policy, "publisher policy"); err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	if !slices.Contains(policy.Archives, digest) {
		return fmt.Errorf("%w: archive digest is not approved", distribution.ErrUntrusted)
	}
	return nil
}

func classifyDiagnostic(err error) diagnosticCode {
	switch {
	case errors.Is(err, distribution.ErrUntrusted):
		return diagnosticUntrusted
	case errors.Is(err, distribution.ErrIntegrity), errors.Is(err, value.ErrInvalidDigest):
		return diagnosticIntegrity
	case errors.Is(err, distribution.ErrCapacity):
		return diagnosticCapacity
	case errors.Is(err, os.ErrNotExist):
		return diagnosticNotFound
	case errors.Is(err, os.ErrExist):
		return diagnosticAlreadyExists
	case errors.Is(err, frame.ErrContractMismatch):
		return diagnosticContractMismatch
	case errors.Is(err, frame.ErrInvalid), errors.Is(err, distribution.ErrInvalid), errors.Is(err, contractgen.ErrInvalid), errors.Is(err, os.ErrInvalid):
		return diagnosticInvalidRequest
	}
	return diagnosticOperationFailed
}
