;; cg_negzero.wat — negative-zero float constants. Go has no -0.0 literal
;; (constant arithmetic is exact, so `float64(-0)` is +0): every constant
;; and global-initializer path must preserve the sign bit some other way.
;; Results are observed as raw bits via reinterpret so the fixture harness
;; compares them exactly.
(module
  ;; Constant emitted inside a function body (SSA OpConstF64/OpConstF32).
  (func (export "f64_negzero_bits") (result i64)
    (i64.reinterpret_f64 (f64.const -0)))
  (func (export "f32_negzero_bits") (result i32)
    (i32.reinterpret_f32 (f32.const -0)))

  ;; The same constants observed through a call, so a folded reinterpret
  ;; could not mask a broken literal.
  (func $nz64 (result f64) (f64.const -0))
  (func $nz32 (result f32) (f32.const -0))
  (func (export "f64_negzero_call_bits") (result i64)
    (i64.reinterpret_f64 (call $nz64)))
  (func (export "f32_negzero_call_bits") (result i32)
    (i32.reinterpret_f32 (call $nz32)))

  ;; Global initializers: -0 must not be treated as "zero value already
  ;; correct", and non-zero negatives must keep their sign.
  (global $gnz64 f64 (f64.const -0))
  (global $gnz32 f32 (f32.const -0))
  (func (export "global_f64_negzero_bits") (result i64)
    (i64.reinterpret_f64 (global.get $gnz64)))
  (func (export "global_f32_negzero_bits") (result i32)
    (i32.reinterpret_f32 (global.get $gnz32)))
  ;; A positive zero needs no initializer.
  (global $gz64 (mut f64) (f64.const 0))
  (global $gz32 (mut f32) (f32.const 0))
  (func (export "global_f64_zero_bits") (result i64)
    (i64.reinterpret_f64 (global.get $gz64)))
  (func (export "global_f32_zero_bits") (result i32)
    (i32.reinterpret_f32 (global.get $gz32)))

  ;; -0 must survive arithmetic identities: x*1, x+(-0), min(-0,+0).
  (func (export "f64_negzero_mul1_bits") (result i64)
    (i64.reinterpret_f64 (f64.mul (f64.const -0) (f64.const 1))))
  (func (export "f64_min_negzero_bits") (result i64)
    (i64.reinterpret_f64 (f64.min (f64.const -0) (f64.const 0))))

  ;; NaN payload constants keep going through the frombits path.
  (func (export "f64_nan_payload_bits") (result i64)
    (i64.reinterpret_f64 (f64.const nan:0x123456)))

  ;; A signaling NaN keeps its bits where nothing computes with it.
  (global $gsnan64 (mut f64) (f64.const nan:0x123456))
  (global $gsnan32 (mut f32) (f32.const -nan:0x123456))
  (func (export "global_f64_signaling_bits") (result i64)
    (i64.reinterpret_f64 (global.get $gsnan64)))
  (func (export "global_f32_signaling_bits") (result i32)
    (i32.reinterpret_f32 (global.get $gsnan32)))
  (func (export "f64_copysign_bits") (param i64 i64) (result i64)
    (i64.reinterpret_f64
      (f64.copysign (f64.reinterpret_i64 (local.get 0)) (f64.reinterpret_i64 (local.get 1)))))
  (func (export "f32_copysign_bits") (param i32 i32) (result i32)
    (i32.reinterpret_f32
      (f32.copysign (f32.reinterpret_i32 (local.get 0)) (f32.reinterpret_i32 (local.get 1)))))
)
