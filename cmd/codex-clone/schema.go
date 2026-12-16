package main

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slim/internal/agent"
	"slim/internal/tools"
	"unicode/utf8"
)

func validate(s agent.Object, v any, path string) error {
	kind := "null"
	switch v.(type) {
	case string:
		kind = "string"
	case bool:
		kind = "boolean"
	case float64:
		kind = "number"
	case []any:
		kind = "array"
	case agent.Object:
		kind = "object"
	}
	want := tools.Str(s, "type")
	if want == "integer" && kind == "number" && math.Trunc(v.(float64)) == v.(float64) {
		kind = "integer"
	}
	if want != "" && kind != want {
		return fmt.Errorf("%s expected %s, got %s", path, want, kind)
	}
	if c, ok := s["const"]; ok && !reflect.DeepEqual(v, c) {
		return fmt.Errorf("%s const mismatch", path)
	}
	if choices, ok := s["enum"].([]any); ok {
		found := false
		for _, c := range choices {
			found = found || reflect.DeepEqual(v, c)
		}
		if !found {
			return fmt.Errorf("%s outside enum", path)
		}
	}
	switch x := v.(type) {
	case agent.Object:
		req, _ := s["required"].([]any)
		for _, k := range req {
			if _, ok := x[fmt.Sprint(k)]; !ok {
				return fmt.Errorf("%s missing %v", path, k)
			}
		}
		props, _ := s["properties"].(agent.Object)
		for k, val := range x {
			sub, ok := props[k].(agent.Object)
			if !ok && s["additionalProperties"] == false {
				return fmt.Errorf("%s unexpected %s", path, k)
			}
			if e := validate(sub, val, path+"."+k); e != nil {
				return e
			}
		}
	case []any:
		if len(x) < tools.Num(s, "minItems", 0) || len(x) > tools.Num(s, "maxItems", math.MaxInt) {
			return fmt.Errorf("%s array length", path)
		}
		sub, _ := s["items"].(agent.Object)
		for i, val := range x {
			if e := validate(sub, val, fmt.Sprintf("%s[%d]", path, i)); e != nil {
				return e
			}
		}
	case string:
		n := utf8.RuneCountInString(x)
		if n < tools.Num(s, "minLength", 0) || n > tools.Num(s, "maxLength", math.MaxInt) {
			return fmt.Errorf("%s length", path)
		}
		if p := tools.Str(s, "pattern"); p != "" {
			match, e := regexp.MatchString(p, x)
			if !match || e != nil {
				return fmt.Errorf("%s pattern mismatch", path)
			}
		}
	case float64:
		lo, l := s["minimum"].(float64)
		hi, h := s["maximum"].(float64)
		if l && x < lo || h && x > hi {
			return fmt.Errorf("%s out of bounds", path)
		}
	}
	return nil
}
