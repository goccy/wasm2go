;; cg_simd_reload.wat — scalar loads after a vector store to where they read.
(module
  (memory (export "memory") 1 1)
  ;; same — a load, a vector store to its address, and the load again.
  (func (export "same") (param $p i32) (param $v i32) (result i32)
    (local $old i32)
    (local.set $old (i32.load (local.get $p)))
    (v128.store (local.get $p) (i32x4.splat (local.get $v)))
    (i32.add (i32.mul (local.get $old) (i32.const 1000)) (i32.load (local.get $p))))
  ;; other — the store goes to an address of its own.
  (func (export "other") (param $p i32) (param $q i32) (param $v i32) (result i32)
    (local $old i32)
    (local.set $old (i32.load (local.get $p)))
    (v128.store (local.get $q) (i32x4.splat (local.get $v)))
    (i32.add (i32.mul (local.get $old) (i32.const 1000)) (i32.load (local.get $p))))
  ;; over — a scalar store, a vector store over it, and a load.
  (func (export "over") (param $p i32) (param $v i32) (result i32)
    (i32.store offset=12 (local.get $p) (i32.const 77))
    (v128.store (local.get $p) (i32x4.splat (local.get $v)))
    (i32.load offset=12 (local.get $p)))
  ;; lane — the store is one of a lane.
  (func (export "lane") (param $p i32) (param $v i32) (result i32)
    (local $old i32)
    (local.set $old (i32.load offset=4 (local.get $p)))
    (v128.store32_lane offset=4 1 (local.get $p) (i32x4.splat (local.get $v)))
    (i32.add (i32.mul (local.get $old) (i32.const 1000)) (i32.load offset=4 (local.get $p))))
  ;; next — the store ends where the load starts.
  (func (export "next") (param $p i32) (param $v i32) (result i32)
    (local $old i32)
    (local.set $old (i32.load offset=16 (local.get $p)))
    (v128.store (local.get $p) (i32x4.splat (local.get $v)))
    (i32.add (i32.mul (local.get $old) (i32.const 1000)) (i32.load offset=16 (local.get $p)))))
