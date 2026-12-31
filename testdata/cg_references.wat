;; cg_references.wat — funcref and externref as parameters, results, locals,
;; globals, block results and operands of select, and across a cycle of tail
;; calls.
(module
  (import "env" "pick" (func $pick (param externref externref i32) (result externref)))

  (global $own (mut funcref) (ref.func $onlyHere))
  (global $none (mut funcref) (ref.null func))
  (global $kept (mut externref) (ref.null extern))
  (elem declare func $later $pick)
  (tag $null)

  ;; Nothing but the global refers to it.
  (func $onlyHere (result i32) (i32.const 1))
  ;; Nothing but ref.func refers to it.
  (func $later (result i32) (i32.const 2))

  ;; the globals, a bit for each that is null, and swaps them
  (func (export "swap") (result i32)
    (local $f funcref)
    (i32.or
      (ref.is_null (global.get $own))
      (i32.shl (ref.is_null (global.get $none)) (i32.const 1)))
    (local.set $f (global.get $own))
    (global.set $own (global.get $none))
    (global.set $none (local.get $f)))

  (func (export "later") (result i32)
    (global.set $own (ref.func $later))
    (i32.or (ref.is_null (global.get $own)) (ref.is_null (ref.func $pick))))

  ;; returns what it kept before
  (func (export "keep") (param externref) (result externref)
    (global.get $kept)
    (global.set $kept (local.get 0)))

  (func $select (export "select") (param externref externref i32) (result externref)
    (select (result externref) (local.get 0) (local.get 1) (local.get 2)))

  (func $two (param externref externref) (result externref externref)
    (local.get 1) (local.get 0))
  (func (export "import") (param externref externref i32) (result externref)
    (call $two (local.get 0) (local.get 1))
    (local.get 2)
    (call $pick))

  ;; the first of the two that is not null, by a block with a result
  (func (export "first") (param externref externref) (result externref)
    (block $done (result externref)
      (drop (br_if $done (local.get 0) (i32.eqz (ref.is_null (local.get 0)))))
      (local.get 1)))

  ;; the two alternately, n times, by a loop on locals; null for n = 0
  (func (export "alternate") (param $a externref) (param $b externref) (param $n i32) (result externref)
    (local $last externref)
    (block $done
      (loop $again
        (br_if $done (i32.eqz (local.get $n)))
        (local.set $last (local.get $a))
        (local.set $a (local.get $b))
        (local.set $b (local.get $last))
        (local.set $n (i32.sub (local.get $n) (i32.const 1)))
        (br $again)))
    (local.get $last))

  ;; $even and $odd call each other, with the references swapped each time
  (func $even (export "cycle") (param externref i32 externref) (result externref)
    (if (i32.eqz (local.get 1)) (then (return (local.get 0))))
    (return_call $odd (local.get 2) (i32.sub (local.get 1) (i32.const 1)) (local.get 0)))
  (func $odd (param externref i32 externref) (result externref)
    (if (i32.eqz (local.get 1)) (then (return (local.get 0))))
    (return_call $even (local.get 2) (i32.sub (local.get 1) (i32.const 1)) (local.get 0)))

  (func $notNull (param externref) (result externref)
    (if (ref.is_null (local.get 0)) (then (throw $null)))
    (local.get 0))
  ;; the first of the two that is not null, by an exception for one that is
  (func (export "caught") (param externref externref) (result externref)
    (local $r externref)
    (try
      (do
        (local.set $r (local.get 1))
        (local.set $r (call $notNull (local.get 0))))
      (catch $null (local.set $r (call $notNull (local.get $r)))))
    (local.get $r))

  ;; a parameter that nothing uses
  (func $ignores (param externref i32) (result i32) (i32.mul (local.get 1) (i32.const 3)))
  (func (export "ignore") (param i32) (result i32)
    (call $ignores (ref.null extern) (local.get 0)))
)
