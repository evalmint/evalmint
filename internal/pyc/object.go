// Package pyc holds the small pieces of Python behaviour the port must reproduce exactly:
// insertion-ordered JSON objects, json.loads and json.dumps (including their error
// messages and number formatting), repr and str of plain values, float formatting,
// round, sum, truthiness, equality, shlex.split and pathlib-style path strings.
//
// Values follow the JSON data model: nil, bool, string, json.Number (an integer
// literal), int or int64 (integers computed in Go), float64, []any and *Object.
package pyc

// Object is a JSON object that keeps insertion order, like a Python dict.
type Object struct {
	keys []string
	vals map[string]any
}

// NewObject returns an empty object. Pairs are alternating keys and values.
func NewObject(pairs ...any) *Object {
	o := &Object{vals: map[string]any{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

// Get returns the value for k.
func (o *Object) Get(k string) (any, bool) {
	if o == nil {
		return nil, false
	}
	v, ok := o.vals[k]
	return v, ok
}

// GetOr returns the value for k, or def when k is missing.
func (o *Object) GetOr(k string, def any) any {
	if v, ok := o.Get(k); ok {
		return v
	}
	return def
}

// Has reports whether k is present.
func (o *Object) Has(k string) bool {
	_, ok := o.Get(k)
	return ok
}

// Set adds or replaces k. A replaced key keeps its position, as in a Python dict.
func (o *Object) Set(k string, v any) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

// Delete removes k.
func (o *Object) Delete(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, kk := range o.keys {
		if kk == k {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			break
		}
	}
}

// Keys returns the keys in insertion order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return append([]string(nil), o.keys...)
}

// Len returns the number of keys.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// Copy returns a shallow copy.
func (o *Object) Copy() *Object {
	c := NewObject()
	for _, k := range o.Keys() {
		c.Set(k, o.vals[k])
	}
	return c
}

// Obj returns a nested object at k, or nil when k is missing or not an object.
func (o *Object) Obj(k string) *Object {
	v, _ := o.Get(k)
	m, _ := v.(*Object)
	return m
}
