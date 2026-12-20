;; cg_threads_m64_narrow.wat — the wasi_thread_spawn scenario of
;; cg_threads_m64.wat by a memory64 module that keeps the wasm32 ABI of
;; wasi-threads: thread-spawn takes its start_arg as an i32 and
;; wasi_thread_start receives it as one, which the module widens to an
;; address itself.
(module
  (import "wasi" "thread-spawn" (func $thread_spawn (param i32) (result i32)))
  (memory (export "memory") i64 1 1 shared)

  ;; arg is the address of the counter to bump, an i32 here.
  (func (export "wasi_thread_start") (param $tid i32) (param $arg i32)
    (drop (i32.atomic.rmw.add (i64.extend_i32_u (local.get $arg)) (i32.const 1)))
    (drop (memory.atomic.notify (i64.extend_i32_u (local.get $arg)) (i32.const -1))))

  ;; Spawn n agents on counter address 64 and wait (each wait bounded to
  ;; 1s, so a lost notify shows as a slow test, not a hang) until the
  ;; counter reaches n. Returns the final counter.
  (func (export "spawn_and_join") (param $n i32) (result i32)
    (local $i i32)
    (i32.atomic.store (i64.const 64) (i32.const 0))
    (block $spawned
      (loop $spawn
        (br_if $spawned (i32.ge_s (local.get $i) (local.get $n)))
        (drop (call $thread_spawn (i32.const 64)))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br $spawn)))
    (block $done
      (loop $wait
        (br_if $done (i32.ge_s (i32.atomic.load (i64.const 64)) (local.get $n)))
        (drop (memory.atomic.wait32 (i64.const 64)
                                    (i32.atomic.load (i64.const 64))
                                    (i64.const 1000000000)))
        (br $wait)))
    (i32.atomic.load (i64.const 64))))
