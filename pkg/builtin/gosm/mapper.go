package gosm

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/andybalholm/cascadia"
	"github.com/tech-engine/goscrapy/pkg/core"
	"github.com/tidwall/gjson"
)

// plan cache to avoid reflection overhead on every call
var planCache sync.Map

type fieldPlan struct {
	index     int
	jsonTag   string
	cssTag    string // raw selector
	cssAttr   string // attr name if @ is used
	xPathTag  string // raw xpath
	xPathAttr string // attr name if @ is used
	isStruct  bool
	isPtr     bool

	// pre-bound setter for speed
	setter func(v reflect.Value, res any)
}

type structPlan struct {
	fields []fieldPlan
}

// Map populates target from source using tags (gos, gos_css, gos_xpath)
func Map(source any, target any) error {
	v := reflect.ValueOf(target)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("target must be a pointer to a struct")
	}

	elem := v.Elem()
	t := elem.Type()

	plan, ok := planCache.Load(t)
	if !ok {
		plan, _ = planCache.LoadOrStore(t, buildPlan(t))
	}

	// normalize raw json once so we don't re-parse per field
	source = normalizeSource(source)

	return executePlan(source, elem, plan.(*structPlan))
}

func normalizeSource(source any) any {
	switch s := source.(type) {
	case []byte:
		if len(s) > 0 && (s[0] == '{' || s[0] == '[') {
			return gjson.ParseBytes(s)
		}
	case string:
		if len(s) > 0 && (s[0] == '{' || s[0] == '[') {
			return gjson.Parse(s)
		}
	}
	return source
}

func buildPlan(t reflect.Type) *structPlan {
	plan := &structPlan{
		fields: make([]fieldPlan, 0, t.NumField()),
	}

	for i := range t.NumField() {
		field := t.Field(i)

		// skip unexported
		if !field.IsExported() {
			continue
		}

		fp := fieldPlan{index: i}

		kind := field.Type.Kind()
		if kind == reflect.Struct || (kind == reflect.Pointer && field.Type.Elem().Kind() == reflect.Struct) {
			fp.isStruct = true
			fp.isPtr = kind == reflect.Pointer
		}

		fp.jsonTag = field.Tag.Get("gos")

		if raw := field.Tag.Get("gos_css"); raw != "" {
			fp.cssTag, fp.cssAttr = parseAttrCSS(raw)
		}

		if raw := field.Tag.Get("gos_xpath"); raw != "" {
			fp.xPathTag, fp.xPathAttr = parseAttrXPath(raw)
		}

		fp.setter = bindSetter(field.Type)

		if fp.isStruct || fp.jsonTag != "" || fp.cssTag != "" || fp.xPathTag != "" {
			plan.fields = append(plan.fields, fp)
		}
	}

	return plan
}

func unwrap(val any) any {
	if slice, ok := val.([]string); ok {
		if len(slice) > 0 {
			return slice[0]
		}
		return ""
	}
	return val
}

func bindSetter(t reflect.Type) func(reflect.Value, any) {
	switch t.Kind() {
	case reflect.Pointer:
		elemType := t.Elem()
		innerSetter := bindSetter(elemType)
		return func(v reflect.Value, val any) {
			if v.IsNil() {
				v.Set(reflect.New(elemType))
			}
			innerSetter(v.Elem(), val)
		}

	case reflect.Slice:
		elemType := t.Elem()
		itemSetter := bindSetter(elemType)
		return func(v reflect.Value, val any) {
			if slice, ok := val.([]string); ok {
				if elemType.Kind() == reflect.String {
					v.Set(reflect.ValueOf(slice))
					return
				}
				// non-string slice: convert elements
				newSlice := reflect.MakeSlice(t, len(slice), len(slice))
				for i, s := range slice {
					itemSetter(newSlice.Index(i), s)
				}
				v.Set(newSlice)
				return
			}
			if res, ok := val.(gjson.Result); ok && res.IsArray() {
				items := res.Array()
				newSlice := reflect.MakeSlice(t, len(items), len(items))
				for i, item := range items {
					itemSetter(newSlice.Index(i), item)
				}
				v.Set(newSlice)
			}
		}

	case reflect.String:
		return func(v reflect.Value, val any) {
			val = unwrap(val)
			if res, ok := val.(gjson.Result); ok {
				v.SetString(res.String())
			} else if s, ok := val.(string); ok {
				v.SetString(s)
			}
		}

	case reflect.Float32, reflect.Float64:
		return func(v reflect.Value, val any) {
			val = unwrap(val)
			if res, ok := val.(gjson.Result); ok {
				v.SetFloat(res.Float())
			} else if s, ok := val.(string); ok {
				f, _ := strconv.ParseFloat(s, 64)
				v.SetFloat(f)
			}
		}

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return func(v reflect.Value, val any) {
			val = unwrap(val)
			if res, ok := val.(gjson.Result); ok {
				v.SetInt(res.Int())
			} else if s, ok := val.(string); ok {
				i, _ := strconv.ParseInt(s, 10, 64)
				v.SetInt(i)
			}
		}

	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return func(v reflect.Value, val any) {
			val = unwrap(val)
			if res, ok := val.(gjson.Result); ok {
				v.SetUint(res.Uint())
			} else if s, ok := val.(string); ok {
				u, _ := strconv.ParseUint(s, 10, 64)
				v.SetUint(u)
			}
		}

	case reflect.Bool:
		return func(v reflect.Value, val any) {
			val = unwrap(val)
			var s string
			if res, ok := val.(gjson.Result); ok {
				if res.Type == gjson.True {
					v.SetBool(true)
					return
				}
				if res.Type == gjson.False {
					v.SetBool(false)
					return
				}
				s = res.String()
			} else if str, ok := val.(string); ok {
				s = str
			} else {
				return
			}

			if s == "" {
				v.SetBool(false)
				return
			}
			b, err := strconv.ParseBool(strings.ToLower(s))
			if err != nil {
				// if not a valid bool string, but not empty, treat as true (existence check)
				v.SetBool(true)
			} else {
				v.SetBool(b)
			}
		}

	case reflect.Struct:
		return func(v reflect.Value, val any) {
			if v.CanAddr() {
				_ = Map(val, v.Addr().Interface())
			}
		}
	}

	return func(v reflect.Value, val any) {}
}

func executePlan(source any, elem reflect.Value, plan *structPlan) error {
	for _, fp := range plan.fields {
		fieldVal := elem.Field(fp.index)

		if fp.isStruct {
			targetField := fieldVal
			if fp.isPtr {
				if fieldVal.IsNil() {
					fieldVal.Set(reflect.New(fieldVal.Type().Elem()))
				}
				targetField = fieldVal
			} else {
				targetField = fieldVal.Addr()
			}

			subSource := source
			if fp.jsonTag != "" {
				if res, ok := getGJSON(source, fp.jsonTag); ok && res.Exists() {
					subSource = res
				}
			}
			if err := Map(subSource, targetField.Interface()); err != nil {
				return err
			}
			continue
		}

		// check tags in priority order
		if fp.jsonTag != "" {
			if res, ok := getGJSON(source, fp.jsonTag); ok && res.Exists() {
				fp.setter(fieldVal, res)
				continue
			}
		}
		if fp.cssTag != "" {
			if res, ok := getCSS(source, fp.cssTag, fp.cssAttr); ok {
				fp.setter(fieldVal, res)
				continue
			}
		}
		if fp.xPathTag != "" {
			if res, ok := getXPath(source, fp.xPathTag, fp.xPathAttr); ok {
				fp.setter(fieldVal, res)
				continue
			}
		}
	}
	return nil
}

func getGJSON(source any, path string) (gjson.Result, bool) {
	switch s := source.(type) {
	case gjson.Result:
		return s.Get(path), true
	case core.IResponseReader:
		body := s.Bytes()
		if len(body) > 0 && (body[0] == '{' || body[0] == '[') {
			return gjson.ParseBytes(body).Get(path), true
		}
	}
	return gjson.Result{}, false
}

// split "selector@attr" into (selector, attr)
func parseAttrCSS(tag string) (string, string) {
	// css has no @ outside strings, escapes and comments, a tag that parses is all selector
	if _, err := cascadia.ParseWithPseudoElement(tag); err == nil {
		return tag, ""
	}

	if i := strings.LastIndex(tag, "@"); i > 0 {
		return tag[:i], strings.TrimSpace(tag[i+1:])
	}
	return tag, ""
}

// split "xpath@attr" into (xpath, attr), an @ after / ( [ , | or :: is xpath's own attribute step
func parseAttrXPath(tag string) (string, string) {
	i := lastTopLevelAt(tag)
	if i <= 0 || !endsStep(tag[:i]) {
		return tag, ""
	}

	return tag[:i], strings.TrimSpace(tag[i+1:])
}

// index of the last @ outside quotes, brackets and parens, -1 if there's none
func lastTopLevelAt(s string) int {
	at := -1
	depth := 0
	var quote byte

	for i := range len(s) {
		c := s[i]
		switch {
		case quote != 0:
			// xpath literals have no escapes
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '[' || c == '(':
			depth++
		case c == ']' || c == ')':
			// a stray closer is left to the engine
			if depth > 0 {
				depth--
			}
		case c == '@' && depth == 0:
			at = i
		}
	}

	return at
}

// reports whether s ends with a name, ] ) or *, the end of a step
func endsStep(s string) bool {
	s = strings.TrimRight(s, " \t\r\n")
	if s == "" {
		return false
	}

	c := s[len(s)-1]
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case c == '_', c == '-', c == '.', c >= 0x80:
		return true
	case c == ']', c == ')', c == '*':
		return true
	}

	return false
}

func getCSS(source any, selector string, attr string) ([]string, bool) {
	resp, ok := source.(core.IResponseReader)
	if !ok {
		return nil, false
	}
	var vals []string
	if attr != "" {
		vals = resp.Css(selector).Attr(attr)
	} else {
		vals = resp.Css(selector).Text()
	}
	return vals, len(vals) > 0
}

func getXPath(source any, path string, attr string) ([]string, bool) {
	resp, ok := source.(core.IResponseReader)
	if !ok {
		return nil, false
	}
	var vals []string
	if attr != "" {
		vals = resp.Xpath(path).Attr(attr)
	} else {
		vals = resp.Xpath(path).Text()
	}
	return vals, len(vals) > 0
}
