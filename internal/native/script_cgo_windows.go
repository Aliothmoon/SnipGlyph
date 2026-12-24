//go:build windows && cgo

package native

/*
#include <stdint.h>
#include <stddef.h>
#include <stdlib.h>

typedef uint8_t* (*sg_script_host)(uintptr_t user, uint8_t* text, size_t len, size_t* reply_len);

extern int32_t sg_script_open(
    sg_script_host host, uintptr_t user,
    const uint8_t* prelude_ptr, size_t prelude_len,
    uint64_t* out_handle);
extern int32_t sg_script_eval(
    uint64_t handle, const uint8_t* code_ptr, size_t code_len,
    uint8_t** out_ptr, size_t* out_len);
extern int32_t sg_script_close(uint64_t handle);

extern uint8_t* sgScriptHost(uintptr_t user, uint8_t* text, size_t len, size_t* reply_len);
*/
import "C"

import (
	"runtime/cgo"
	"unsafe"
)

// ScriptRuntime is a JavaScript global scope (QuickJS). It serves one call at a time.
type ScriptRuntime struct {
	handle C.uint64_t
	host   cgo.Handle
}

// NewScriptRuntime runs prelude in a new global scope, where __host(text) calls host and returns
// its reply, or undefined when host reports none.
func NewScriptRuntime(prelude string, host func(text string) (reply string, ok bool)) (*ScriptRuntime, error) {
	if err := checkABI(); err != nil {
		return nil, err
	}
	s := &ScriptRuntime{host: cgo.NewHandle(host)}
	p, n := cSlicePtrLen([]byte(prelude))
	err := callFFI("script_open", func() C.int32_t {
		return C.sg_script_open(C.sg_script_host(C.sgScriptHost), C.uintptr_t(s.host), p, n, &s.handle)
	})
	if err != nil {
		s.host.Delete()
		return nil, err
	}
	return s, nil
}

// Eval runs code and returns its completion value as a string, empty for undefined and null.
func (s *ScriptRuntime) Eval(code string) (string, error) {
	p, n := cSlicePtrLen([]byte(code))
	var out *C.uint8_t
	var outLen C.size_t
	err := callFFI("script_eval", func() C.int32_t {
		return C.sg_script_eval(s.handle, p, n, &out, &outLen)
	})
	if err != nil {
		return "", err
	}
	return string(takeBytes(out, outLen)), nil
}

// Close frees the global scope.
func (s *ScriptRuntime) Close() error {
	err := callFFI("script_close", func() C.int32_t { return C.sg_script_close(s.handle) })
	s.host.Delete()
	return err
}

//export sgScriptHost
func sgScriptHost(user C.uintptr_t, text *C.uint8_t, n C.size_t, replyLen *C.size_t) *C.uint8_t {
	host := cgo.Handle(user).Value().(func(string) (string, bool))
	reply, ok := host(C.GoStringN((*C.char)(unsafe.Pointer(text)), C.int(n)))
	if !ok {
		return nil
	}
	*replyLen = C.size_t(len(reply))
	return (*C.uint8_t)(unsafe.Pointer(C.CString(reply)))
}
