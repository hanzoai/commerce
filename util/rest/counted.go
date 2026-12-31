package rest

import (
	"reflect"

	"hanzo.ai/commerce/util/json"
)

// A kind with a stock count tells "no count" from zero, both ways: a record with
// none is shown without one, and a write states one only by changing it.
type counter interface {
	Count() (int, bool)
	Stated(body []byte, was int, had bool)
}

type replacing interface{ Replaces() error }

// decode reads a written body into entity, which holds what is stored of it.
func decode(body []byte, entity any) error {
	c, counts := entity.(counter)
	var was int
	var had bool
	if counts {
		was, had = c.Count()
	}
	if err := json.DecodeBytes(body, entity); err != nil {
		return err
	}
	if counts {
		c.Stated(body, was, had)
	}
	return nil
}

// shown is entity as a caller reads it.
func shown(entity any) any {
	c, ok := entity.(counter)
	if !ok {
		return entity
	}
	if _, has := c.Count(); has {
		return entity
	}
	fields := map[string]any{}
	if json.DecodeBytes(json.EncodeBytes(entity), &fields) != nil {
		return entity
	}
	delete(fields, "inventory")
	return fields
}

// shownAll is a page of a kind as a caller reads it.
func shownAll(entities any) any {
	v := reflect.Indirect(reflect.ValueOf(entities))
	if v.Kind() != reflect.Slice || v.Len() == 0 {
		return entities
	}
	if _, ok := v.Index(0).Interface().(counter); !ok {
		return entities
	}
	out := make([]any, v.Len())
	for i := range out {
		out[i] = shown(v.Index(i).Interface())
	}
	return out
}
