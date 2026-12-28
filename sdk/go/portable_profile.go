package frame

import framevalue "github.com/Tangerg/frame/sdk/go/value"

type PortableProfileLimits struct {
	framevalue.PortableProfileLimits
	MaxMethods             int `json:"maxMethods"`
	MaxCommandIDCharacters int `json:"maxCommandIDCharacters"`
}

// PortableProfile is the published schema dialect, limits and capability
// vocabulary.
type PortableProfile struct {
	ConflictCode string                   `json:"conflictCode"`
	Protocol     string                   `json:"protocol"`
	Limits       PortableProfileLimits    `json:"limits"`
	Pattern      framevalue.PatternSyntax `json:"pattern"`
	Formats      framevalue.StringFormats `json:"formats"`
	Schema       framevalue.SchemaProfile `json:"schema"`
}

func CurrentPortableProfile() PortableProfile {
	return PortableProfile{
		ConflictCode: ConflictCode,
		Protocol:     CapabilityProtocol,
		Limits: PortableProfileLimits{
			PortableProfileLimits:  framevalue.PortableLimits(),
			MaxMethods:             MaxCapabilityMethods,
			MaxCommandIDCharacters: MaxCommandIDCharacters,
		},
		Pattern: framevalue.ProfilePatternSyntax(),
		Formats: framevalue.ProfileStringFormats(),
		Schema:  framevalue.ProfileSchema(),
	}
}
