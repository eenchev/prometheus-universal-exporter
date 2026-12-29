package mailauth

import "github.com/eenchev/prometheus-universal-exporter/internal/schemarule"

// SchemaRule is what the configuration schema holds request.auth to
// for a type that speaks netAuthMechanisms and no other: the common key's
// own rule allows every mechanism any type speaks.
func SchemaRule() map[string]any {
	return map[string]any{"properties": map[string]any{"auth": map[string]any{"enum": schemarule.OptionalEnum(netAuthMechanisms)}}}
}
