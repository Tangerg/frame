package value

import (
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type numberInterval struct {
	lower, upper float64
	integer      bool
}

func interval(schema *jsonschema.Schema, kind SchemaType) numberInterval {
	rule := numberInterval{lower: math.Inf(-1), upper: math.Inf(1), integer: kind == SchemaTypeInteger}
	for _, limit := range []*big.Rat{schema.Minimum, schema.ExclusiveMinimum} {
		if limit != nil {
			bound, _ := limit.Float64()
			rule.lower = max(rule.lower, bound)
		}
	}
	for _, limit := range []*big.Rat{schema.Maximum, schema.ExclusiveMaximum} {
		if limit != nil {
			bound, _ := limit.Float64()
			rule.upper = min(rule.upper, bound)
		}
	}
	return rule
}

type numericItems struct {
	item *jsonschema.Schema
	numberInterval
}

// Replace only the array's per-item dispatch before publishing the schema.
// References to the item itself still use the original, exact predicate.
func (d *schemaDocument) compileNumericItems() error {
	for pointer, index := range d.graph.paths {
		kind := d.graph.nodes[index].itemType
		if !kind.numeric() {
			continue
		}
		array, err := d.schemaAt(pointer)
		if err != nil {
			return err
		}
		item := array.Items2020
		rule := numericItems{item, interval(item, kind)}
		array.Items2020 = nil
		array.Extensions = append(array.Extensions, rule)
	}
	return nil
}

func (n numericItems) Validate(ctx *jsonschema.ValidatorContext, value any) {
	items, _ := value.([]any)
	for i, item := range items {
		if number, ok := item.(json.Number); ok && n.inside(number) {
			continue
		}
		if err := ctx.Validate(n.item, item, []string{strconv.Itoa(i)}); err != nil {
			ctx.AddErr(err)
		}
	}
}

func (n numberInterval) inside(number json.Number) bool {
	text := number.String()
	if n.integer && strings.ContainsAny(text, ".eE") {
		return false
	}
	// Rounding is monotone. Strict separation proves the exact order, but
	// ties (even at zero), overflow and all refusals need the exact engine.
	f, err := strconv.ParseFloat(text, 64)
	return err == nil && n.lower < f && f < n.upper
}
