(module
  ;; The export raises the unreachable trap, a helper of the base package
  ;; in multi-package output, from five places, so its package's assembly
  ;; names the helper's wrapper through a macro (see asmMacros in
  ;; internal/gcasm).

  ;; mix: a long dependent chain, padding it past the chunk budget.
  (func $mix (param $a i32) (result i32)
    (local $x i32)
    (local.set $x (i32.mul (local.get $a) (i32.const 31)))
    (local.set $x (i32.xor (local.get $x) (i32.const 0x9e3779b9)))
    (local.set $x (i32.add (local.get $x) (i32.shr_u (local.get $x) (i32.const 7))))
    (local.set $x (i32.mul (local.get $x) (i32.const 0x01000193)))
    (local.set $x (i32.xor (local.get $x) (i32.shl (local.get $x) (i32.const 13))))
    (local.set $x (i32.add (local.get $x) (i32.const 12345)))
    (local.set $x (i32.sub (local.get $x) (i32.rotl (local.get $a) (i32.const 17))))
    (i32.add (local.get $x) (i32.shr_s (local.get $x) (i32.const 3))))

  (func (export "run") (param $x i32) (result i32)
    (if (i32.eq (local.get $x) (i32.const 1)) (then unreachable))
    (if (i32.eq (local.get $x) (i32.const 2)) (then unreachable))
    (if (i32.eq (local.get $x) (i32.const 3)) (then unreachable))
    (if (i32.eq (local.get $x) (i32.const 4)) (then unreachable))
    (if (i32.eq (local.get $x) (i32.const 5)) (then unreachable))
    (i32.add
      (call $mix (local.get $x))
      (call $mix (i32.add (local.get $x) (i32.const 1))))))
