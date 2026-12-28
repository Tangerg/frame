package main

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Tangerg/frame/internal/localfile"
	"github.com/Tangerg/frame/runtime/distribution"
	"github.com/Tangerg/frame/sdk/go"
	framevalue "github.com/Tangerg/frame/sdk/go/value"
)

func runPackage(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("frame package", flag.ContinueOnError)
	source := flags.String("source", "", "directory of the release (default: the directory of the manifest)")
	manifestPath := flags.String("manifest", "", "manifest of the release (default: "+distribution.ManifestName+" in the source directory)")
	destination := flags.String("out", "", "new archive")
	if err := parseFlags(flags, args, output); err != nil {
		return err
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
	manifest, err := distribution.ReadSourceManifest(*manifestPath, distribution.DefaultLimits().MaxManifestBytes)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(*destination), ".frame-package-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	digest := framevalue.NewDigester()
	release, err := distribution.Build(context.Background(), *source, manifest, io.MultiWriter(temp, digest))
	if err == nil {
		err = temp.Sync()
	}
	if err = errors.Join(err, temp.Close()); err != nil {
		return err
	}
	if err = os.Link(temp.Name(), *destination); err != nil {
		return err
	}
	return writeJSON(output, packageReceipt{ArchiveDigest: digest.Digest(), ReleaseDigest: release.Digest, Manifest: release.Manifest})
}

type packageReceipt struct {
	ArchiveDigest framevalue.Digest     `json:"archiveDigest"`
	ReleaseDigest framevalue.Digest     `json:"releaseDigest"`
	Manifest      distribution.Manifest `json:"manifest"`
}

type inspection struct {
	packageReceipt
	PublisherTrust publisherTrustStatus `json:"publisherTrust"`
}

type publisherTrustStatus string
type diagnosticCode string

const (
	publisherNotAssessed   publisherTrustStatus = "not_assessed"
	publisherPinnedArchive publisherTrustStatus = "pinned_archive"
	publisherSignedArchive publisherTrustStatus = "signed_archive"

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
	Archives []framevalue.Digest `json:"allowedArchiveDigests"`
}

func runInspect(args []string, output io.Writer) error {
	options, err := parseArchiveOptions("frame inspect", args, output, nil)
	if err != nil {
		return err
	}
	return inspectArchive(output, options)
}

func runVerify(args []string, output io.Writer) error {
	options, err := parseArchiveOptions("frame verify", args, output, func(flags *flag.FlagSet, options *archiveOptions) {
		flags.StringVar(&options.expected, "digest", "", "expected digest of the archive")
		flags.StringVar(&options.policy, "policy", "", "JSON file with the archive digests that you trust")
		flags.StringVar(&options.publisherKey, "publisher-key", "", "PEM file with the Ed25519 public key of a publisher that you trust")
		flags.StringVar(&options.signature, "signature", "", "file with the publisher's signature of the archive")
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

func parseArchiveOptions(command string, args []string, output io.Writer, register func(*flag.FlagSet, *archiveOptions)) (archiveOptions, error) {
	var options archiveOptions
	flags := flag.NewFlagSet(command+" <archive>", flag.ContinueOnError)
	format := flags.String("format", string(jsonFormat), "report format (json or text)")
	if register != nil {
		register(flags, &options)
	}
	if len(args) != 0 && !strings.HasPrefix(args[0], "-") {
		options.archive, args = args[0], args[1:]
	}
	if err := parseFlags(flags, args, output); err != nil {
		return archiveOptions{}, err
	}
	if options.archive == "" {
		return archiveOptions{}, fmt.Errorf("%w: provide an archive, then the options", frame.ErrInvalid)
	}
	if flags.NArg() != 0 || (*format != string(jsonFormat) && *format != string(textFormat)) {
		return archiveOptions{}, fmt.Errorf("%w: --format is json or text, and no argument may follow the options", frame.ErrInvalid)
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
	var pin *framevalue.Digest
	if options.expected != "" {
		expected, err := framevalue.ParseDigest(options.expected)
		if err != nil {
			return fmt.Errorf("%w: --digest: %w", frame.ErrInvalid, err)
		}
		pin = &expected
	}
	verified, err := distribution.VerifyArchive(context.Background(), options.archive, pin, limits)
	if err != nil {
		return err
	}
	result := inspection{
		packageReceipt: packageReceipt{ArchiveDigest: verified.ArchiveDigest, ReleaseDigest: verified.Release.Digest, Manifest: verified.Release.Manifest},
		PublisherTrust: publisherNotAssessed,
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

func checkPublisherSignature(options archiveOptions, digest framevalue.Digest, limits distribution.Limits) error {
	keyFile, err := localfile.ReadRegular(options.publisherKey, limits.MaxManifestBytes)
	if err != nil {
		return err
	}
	block, remainder := pem.Decode(keyFile)
	if block == nil || block.Type != "PUBLIC KEY" || strings.TrimSpace(string(remainder)) != "" {
		return fmt.Errorf("%w: the file of --publisher-key must contain one PEM block of type PUBLIC KEY", frame.ErrInvalid)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	key, ok := parsed.(ed25519.PublicKey)
	if !ok {
		return fmt.Errorf("%w: the publisher key must be an Ed25519 key", frame.ErrInvalid)
	}
	signature, err := localfile.ReadRegular(options.signature, ed25519.SignatureSize)
	if err != nil {
		return err
	}
	return distribution.VerifyArchiveSignature(digest, key, signature)
}

func (r inspection) write(output io.Writer, format reportFormat) error {
	if format == jsonFormat {
		return writeJSON(output, r)
	}
	_, err := fmt.Fprintf(output, `package: %s
version: %s
archive digest: %s
release digest: %s
publisher trust: %s
`,
		r.Manifest.Package, r.Manifest.Version, r.ArchiveDigest, r.ReleaseDigest, r.PublisherTrust)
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

func checkPublisherPolicy(path string, digest framevalue.Digest, limits distribution.Limits) error {
	data, err := localfile.ReadRegular(path, limits.MaxManifestBytes)
	if err != nil {
		return err
	}
	var policy publisherPolicy
	if err = framevalue.DecodeValue(data, &policy, "publisher policy"); err != nil {
		return errors.Join(frame.ErrInvalid, err)
	}
	if !slices.Contains(policy.Archives, digest) {
		return fmt.Errorf("%w: the policy does not list the archive digest %s", distribution.ErrUntrusted, digest)
	}
	return nil
}

func classifyDiagnostic(err error) diagnosticCode {
	switch {
	case errors.Is(err, distribution.ErrUntrusted):
		return diagnosticUntrusted
	case errors.Is(err, distribution.ErrIntegrity):
		return diagnosticIntegrity
	case errors.Is(err, frame.ErrCapacity):
		return diagnosticCapacity
	case errors.Is(err, os.ErrNotExist):
		return diagnosticNotFound
	case errors.Is(err, os.ErrExist):
		return diagnosticAlreadyExists
	case errors.Is(err, frame.ErrContractMismatch):
		return diagnosticContractMismatch
	case errors.Is(err, frame.ErrInvalid), errors.Is(err, os.ErrInvalid):
		return diagnosticInvalidRequest
	}
	return diagnosticOperationFailed
}
