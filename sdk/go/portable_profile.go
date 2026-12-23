package frame

import (
	"github.com/Tangerg/frame/sdk/go/value"
	"github.com/Tangerg/scope/jsonschema"
)

type PortableProfileLimits struct {
	value.PortableProfileLimits
	MaxMethods             int `json:"maxMethods"`
	MaxCommandIDCharacters int `json:"maxCommandIDCharacters"`
}

// PortableProfile is the published schema dialect, limits and capability
// vocabulary.
type PortableProfile struct {
	ConflictCode       string                `json:"conflictCode"`
	Protocol           string                `json:"protocol"`
	Limits             PortableProfileLimits `json:"limits"`
	Pattern            value.PatternSyntax   `json:"pattern"`
	ResourceURIPattern string                `json:"resourceUriPattern"`
	Formats            value.StringFormats   `json:"formats"`
	Schema             value.SchemaProfile   `json:"schema"`
}

func CurrentPortableProfile() PortableProfile {
	return PortableProfile{
		ConflictCode: ConflictCode,
		Protocol:     CapabilityProtocol,
		Limits: PortableProfileLimits{
			PortableProfileLimits:  value.PortableLimits(),
			MaxMethods:             MaxCapabilityMethods,
			MaxCommandIDCharacters: MaxCommandIDCharacters,
		},
		Pattern:            value.ProfilePatternSyntax(),
		ResourceURIPattern: jsonschema.ResourceURIPattern,
		Formats:            value.ProfileStringFormats(),
		Schema:             value.ProfileSchema(),
	}
}
