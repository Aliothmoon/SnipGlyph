package config

import "reflect"

// Clone returns a deep copy of c: its slices, maps and pointers are copied too, so the copy
// can be read on another goroutine while c keeps changing.
func (c Config) Clone() Config {
	out := c
	deepCopyValue(reflect.ValueOf(&out).Elem())
	return out
}

// deepCopyValue replaces every slice, map and pointer reachable from v with a copy.
func deepCopyValue(v reflect.Value) {
	switch v.Kind() {
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if f := v.Field(i); f.CanSet() {
				deepCopyValue(f)
			}
		}
	case reflect.Array:
		for i := 0; i < v.Len(); i++ {
			deepCopyValue(v.Index(i))
		}
	case reflect.Slice:
		if v.IsNil() {
			return
		}
		cp := reflect.MakeSlice(v.Type(), v.Len(), v.Len())
		reflect.Copy(cp, v)
		for i := 0; i < cp.Len(); i++ {
			deepCopyValue(cp.Index(i))
		}
		v.Set(cp)
	case reflect.Map:
		if v.IsNil() {
			return
		}
		cp := reflect.MakeMapWithSize(v.Type(), v.Len())
		for it := v.MapRange(); it.Next(); {
			val := reflect.New(it.Value().Type()).Elem()
			val.Set(it.Value())
			deepCopyValue(val)
			cp.SetMapIndex(it.Key(), val)
		}
		v.Set(cp)
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		cp := reflect.New(v.Type().Elem())
		cp.Elem().Set(v.Elem())
		deepCopyValue(cp.Elem())
		v.Set(cp)
	}
}
