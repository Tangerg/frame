package value

import (
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Only these item schemas can be satisfied by proving a type and an interval.
func numericItemType(items any) SchemaType {
	schema, _ := items.(map[string]any)
	kind, _ := schema[KeywordType].(string)
	if kind != string(SchemaTypeNumber) && kind != string(SchemaTypeInteger) {
		return ""
	}
	for key := range schema {
		switch key {
		case KeywordType, KeywordMinimum, KeywordMaximum, KeywordExclusiveMinimum, KeywordExclusiveMaximum:
		default:
			return ""
		}
	}
	return SchemaType(kind)
}

type numericItems struct {
	item         *jsonschema.Schema
	lower, upper float64
	integer      bool
}

// Replace only the array's per-item dispatch before publishing the schema.
// References to the item itself still use the original, exact predicate.
func (d *schemaDocument) compileNumericItems() error {
	for pointer, index := range d.graph.paths {
		kind := d.graph.nodes[index].numericItems
		if kind == "" {
			continue
		}
		array, err := d.schemaAt(pointer)
		if err != nil {
			return err
		}
		item := array.Items2020
		rule := numericItems{item: item, lower: math.Inf(-1), upper: math.Inf(1), integer: kind == SchemaTypeInteger}
		for _, limit := range []*big.Rat{item.Minimum, item.ExclusiveMinimum} {
			if limit != nil {
				bound, _ := limit.Float64()
				rule.lower = max(rule.lower, bound)
			}
		}
		for _, limit := range []*big.Rat{item.Maximum, item.ExclusiveMaximum} {
			if limit != nil {
				bound, _ := limit.Float64()
				rule.upper = min(rule.upper, bound)
			}
		}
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

func (n numericItems) inside(number json.Number) bool {
	text := number.String()
	if n.integer && strings.ContainsAny(text, ".eE") {
		return false
	}
	// Rounding is monotone. Strict separation proves the exact order, but
	// ties (even at zero), overflow and all refusals need the exact engine.
	f, err := strconv.ParseFloat(text, 64)
	return err == nil && n.lower < f && f < n.upper
}
