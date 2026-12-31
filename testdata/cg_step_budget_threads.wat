;; cg_step_budget_threads.wat — threads that say that they run, and then: one
;; started with 0 loops, one started with 1 waits on a word that nothing
;; changes, and one started with 2 ends. spin starts the first two and loops;
;; join starts them and waits as pthread_join does; early starts the second and
;; waits before it takes a step after that; short starts the third; alone does
;; the same loop as spin without a thread; pause waits for a nanosecond.
(module
  (import "wasi" "thread-spawn" (func $thread_spawn (param i32) (result i32)))
  (import "env" "running" (func $running))
  (memory (export "memory") 1 1 shared)

  (func $loop
    (loop $l (br $l)))

  (func $wait
    (drop (memory.atomic.wait32 (i32.const 128) (i32.const 0) (i64.const -1))))

  (func (export "wasi_thread_start") (param $tid i32) (param $arg i32)
    (call $running)
    (if (i32.eqz (local.get $arg)) (then (call $loop)))
    (if (i32.eq (local.get $arg) (i32.const 1)) (then (call $wait))))

  (func $start
    (drop (call $thread_spawn (i32.const 0)))
    (drop (call $thread_spawn (i32.const 1))))

  (func (export "spin") (call $start) (call $loop))
  (func (export "join") (call $start) (call $wait))
  (func (export "early")
    (drop (call $thread_spawn (i32.const 1)))
    (drop (memory.atomic.wait32 (i32.const 128) (i32.const 0) (i64.const -1))))
  (func (export "short") (drop (call $thread_spawn (i32.const 2))))
  (func (export "alone") (call $loop))
  (func (export "pause")
    (drop (memory.atomic.wait32 (i32.const 128) (i32.const 0) (i64.const 1))))
  (func (export "count") (param $n i32) (result i32)
    (local $i i32)
    (loop $l
      (local.set $i (i32.add (local.get $i) (i32.const 1)))
      (br_if $l (i32.lt_u (local.get $i) (local.get $n))))
    (local.get $i)))
