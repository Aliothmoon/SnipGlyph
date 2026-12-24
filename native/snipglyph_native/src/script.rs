//! JavaScript runtime (QuickJS-ng) whose single native function hands a JSON string to the host.

use rquickjs_sys as js;
use std::ffi::{CString, c_char, c_int, c_void};
use std::ptr;

/// Receives the text passed to `__host(text)` and returns a malloc'ed reply, or null for `undefined`.
pub type HostCall = unsafe extern "C" fn(user: usize, text: *const u8, len: usize, reply_len: *mut usize) -> *mut u8;

unsafe extern "C" {
    fn free(p: *mut c_void);
}

pub struct Runtime {
    rt: *mut js::JSRuntime,
    ctx: *mut js::JSContext,
    // Boxed: the context keeps its address.
    host: Box<(HostCall, usize)>,
}

impl Drop for Runtime {
    fn drop(&mut self) {
        unsafe {
            js::JS_UpdateStackTop(self.rt);
            js::JS_FreeContext(self.ctx);
            js::JS_FreeRuntime(self.rt);
        }
    }
}

unsafe extern "C" fn call_host(
    ctx: *mut js::JSContext,
    _this: js::JSValue,
    argc: c_int,
    argv: *mut js::JSValue,
) -> js::JSValue {
    unsafe {
        if argc < 1 {
            return js::JS_UNDEFINED;
        }
        let mut len = 0usize;
        let text = js::JS_ToCStringLen(ctx, &mut len, *argv);
        if text.is_null() {
            return js::JS_EXCEPTION;
        }
        let (host, user) = *(js::JS_GetContextOpaque(ctx) as *const (HostCall, usize));
        let mut reply_len = 0usize;
        let reply = host(user, text.cast(), len, &mut reply_len);
        js::JS_FreeCString(ctx, text);
        if reply.is_null() {
            return js::JS_UNDEFINED;
        }
        let value = js::JS_NewStringLen(ctx, reply as *const c_char, reply_len as _);
        free(reply.cast());
        value
    }
}

impl Runtime {
    pub fn new(host: HostCall, user: usize, prelude: &str) -> Result<Runtime, String> {
        unsafe {
            let rt = js::JS_NewRuntime();
            if rt.is_null() {
                return Err("out of memory".to_string());
            }
            let ctx = js::JS_NewContext(rt);
            if ctx.is_null() {
                js::JS_FreeRuntime(rt);
                return Err("out of memory".to_string());
            }
            let this = Runtime { rt, ctx, host: Box::new((host, user)) };
            js::JS_SetContextOpaque(ctx, ptr::from_ref(&*this.host).cast_mut().cast());
            let global = js::JS_GetGlobalObject(ctx);
            let name = c"__host".as_ptr();
            let func = js::JS_NewCFunction2(ctx, Some(call_host), name, 1, js::JSCFunctionEnum_JS_CFUNC_generic, 0);
            js::JS_SetPropertyStr(ctx, global, name, func);
            js::JS_FreeValue(ctx, global);
            this.eval(prelude)?;
            Ok(this)
        }
    }

    /// Runs `code` in the global scope, then every job it queued, and returns its completion value
    /// as a string, empty for `undefined` and `null`.
    pub fn eval(&self, code: &str) -> Result<String, String> {
        let src = CString::new(code).map_err(|_| "script contains a NUL character".to_string())?;
        unsafe {
            // Calls arrive on whichever OS thread Go is using.
            js::JS_UpdateStackTop(self.rt);
            let flags = js::JS_EVAL_TYPE_GLOBAL as c_int;
            let value = js::JS_Eval(self.ctx, src.as_ptr(), code.len() as _, c"<eval>".as_ptr(), flags);
            if js::JS_IsException(value) {
                return Err(self.take_exception());
            }
            let mut job_ctx = ptr::null_mut();
            loop {
                match js::JS_ExecutePendingJob(self.rt, &mut job_ctx) {
                    0 => break,
                    n if n < 0 => {
                        js::JS_FreeValue(self.ctx, value);
                        return Err(self.take_exception());
                    }
                    _ => {}
                }
            }
            let text = if js::JS_IsUndefined(value) || js::JS_IsNull(value) {
                Some(String::new())
            } else {
                self.text(value)
            };
            js::JS_FreeValue(self.ctx, value);
            text.ok_or_else(|| self.take_exception())
        }
    }

    unsafe fn text(&self, value: js::JSValue) -> Option<String> {
        unsafe {
            let mut len = 0usize;
            let p = js::JS_ToCStringLen(self.ctx, &mut len, value);
            if p.is_null() {
                return None;
            }
            let bytes = std::slice::from_raw_parts(p.cast::<u8>(), len);
            let text = String::from_utf8_lossy(bytes).into_owned();
            js::JS_FreeCString(self.ctx, p);
            Some(text)
        }
    }

    unsafe fn take_exception(&self) -> String {
        unsafe {
            let error = js::JS_GetException(self.ctx);
            let mut message = self.text(error).unwrap_or_else(|| "script failed".to_string());
            if js::JS_IsError(error) {
                let stack = js::JS_GetPropertyStr(self.ctx, error, c"stack".as_ptr());
                if js::JS_IsString(stack)
                    && let Some(trace) = self.text(stack)
                    && !trace.trim().is_empty()
                {
                    message = format!("{message}\n{}", trace.trim_end());
                }
                js::JS_FreeValue(self.ctx, stack);
            }
            js::JS_FreeValue(self.ctx, error);
            message
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    unsafe extern "C" {
        fn malloc(n: usize) -> *mut c_void;
    }

    unsafe extern "C" fn echo(user: usize, text: *const u8, len: usize, reply_len: *mut usize) -> *mut u8 {
        unsafe {
            if len == 0 {
                return ptr::null_mut();
            }
            assert_eq!(user, 7);
            let p = malloc(len) as *mut u8;
            ptr::copy_nonoverlapping(text, p, len);
            *reply_len = len;
            p
        }
    }

    #[test]
    fn evaluates_and_calls_the_host() {
        let rt = Runtime::new(echo, 7, "globalThis.echo = v => JSON.parse(__host(JSON.stringify(v)));").unwrap();
        assert_eq!(rt.eval("echo({a: '中文 🎈'}).a").unwrap(), "中文 🎈");
        assert_eq!(rt.eval("var kept = 41; undefined").unwrap(), "");
        assert_eq!(rt.eval("kept + 1").unwrap(), "42");
        assert_eq!(rt.eval("typeof __host('')").unwrap(), "undefined");
        assert_eq!(rt.eval("let done = 0; Promise.resolve().then(() => { done = 1 }); null").unwrap(), "");
        assert_eq!(rt.eval("done").unwrap(), "1");
        assert_eq!(rt.eval("[...'ab'].map(c => `${c}!`).join()").unwrap(), "a!,b!");
    }

    #[test]
    fn reports_errors_and_stays_usable() {
        let rt = Runtime::new(echo, 7, "").unwrap();
        assert!(rt.eval("throw new Error('boom')").unwrap_err().starts_with("Error: boom"));
        assert!(rt.eval("let = ;").unwrap_err().starts_with("SyntaxError"));
        assert!(rt.eval("(function f() { f() })()").unwrap_err().contains("stack"));
        assert!(rt.eval("Symbol('s')").is_err());
        assert_eq!(rt.eval("1 + 1").unwrap(), "2");
    }

    #[test]
    fn runs_on_another_thread() {
        struct Shared(Runtime);
        unsafe impl Send for Shared {}
        let shared = Shared(Runtime::new(echo, 7, "").unwrap());
        let out = std::thread::spawn(move || {
            let shared = shared;
            shared.0.eval("[3, 1, 2].sort().join('')")
        });
        assert_eq!(out.join().unwrap().unwrap(), "123");
    }
}
