;; cg_tables.wat — the instructions that read and change tables: table.get,
;; table.set, table.size, table.grow, table.fill and table.copy, and what calls
;; through a table reach after them.
(module
  (type $number (func (result i32)))
  (type $count (func (param i32 i32) (result i32)))
  (tag $thrown (param i32))

  (table $f 2 8 funcref)
  (table $g 3 funcref)
  (table $x 1 externref)
  (elem (table $f) (i32.const 0) func $one $two)
  (elem declare func $later $throws $down $up)
  ;; Nothing but the global refers to $ofGlobal.
  (global $kept funcref (ref.func $ofGlobal))

  (func $one (type $number) (i32.const 1))
  (func $two (type $number) (i32.const 2))
  ;; Only code puts these into a table.
  (func $later (type $number) (i32.const 3))
  (func $ofGlobal (type $number) (i32.const 4))
  (func $throws (type $number) (throw $thrown (i32.const 5)))

  (func $call (export "call") (param i32) (result i32)
    (call_indirect $f (type $number) (local.get 0)))
  (func (export "callOther") (param i32) (result i32)
    (call_indirect $g (type $number) (local.get 0)))
  (func (export "isNull") (param i32) (result i32)
    (ref.is_null (table.get $f (local.get 0))))
  (func (export "setLater") (param i32) (table.set $f (local.get 0) (ref.func $later)))
  (func (export "setGlobal") (param i32) (table.set $f (local.get 0) (global.get $kept)))
  (func (export "setNull") (param i32) (table.set $f (local.get 0) (ref.null func)))

  ;; swaps two elements
  (func (export "swap") (param i32 i32) (local $first funcref)
    (local.set $first (table.get $f (local.get 0)))
    (table.set $f (local.get 0) (table.get $f (local.get 1)))
    (table.set $f (local.get 1) (local.get $first)))

  (func (export "size") (result i32) (table.size $f))
  ;; the size, the result of the growth and the size after it, two digits each
  (func (export "grow") (param i32) (result i32) (local $before i32) (local $result i32)
    (local.set $before (table.size $f))
    (local.set $result (table.grow $f (ref.func $later) (local.get 0)))
    (i32.add
      (i32.add (i32.mul (local.get $before) (i32.const 10000)) (i32.mul (local.get $result) (i32.const 100)))
      (table.size $f)))

  (func (export "fill") (param i32 i32)
    (table.fill $f (local.get 0) (global.get $kept) (local.get 1)))
  (func (export "copy") (param i32 i32 i32)
    (table.copy $f $f (local.get 0) (local.get 1) (local.get 2)))
  (func (export "copyOther") (param i32 i32 i32)
    (table.copy $g $f (local.get 0) (local.get 1) (local.get 2)))

  ;; a constant index that no table has, and an element that nothing uses
  (func (export "getOut") (drop (table.get $f (i32.const -1))))
  (func (export "setOut") (table.set $f (i32.const -1) (ref.null func)))
  (func (export "callOut") (result i32) (call_indirect $f (type $number) (i32.const -1)))
  (func (export "getUnused") (param i32) (drop (table.get $f (local.get 0))))

  (func (export "put") (param i32 externref) (table.set $x (local.get 0) (local.get 1)))
  (func (export "take") (param i32) (result externref) (table.get $x (local.get 0)))
  (func (export "growValues") (param externref i32) (result i32)
    (table.grow $x (local.get 0) (local.get 1)))

  ;; the exception of a function that only code puts into the table
  (func (export "caught") (result i32)
    (table.set $f (i32.const 0) (ref.func $throws))
    (try (result i32)
      (do (call $call (i32.const 0)))
      (catch $thrown)))

  ;; $down and $up call each other through the table, $n times
  (func $down (type $count)
    (if (i32.eqz (local.get 0)) (then (return (local.get 1))))
    (return_call_indirect $g (type $count)
      (i32.sub (local.get 0) (i32.const 1)) (i32.add (local.get 1) (i32.const 1)) (i32.const 1)))
  (func $up (type $count)
    (if (i32.eqz (local.get 0)) (then (return (local.get 1))))
    (return_call_indirect $g (type $count)
      (i32.sub (local.get 0) (i32.const 1)) (i32.add (local.get 1) (i32.const 2)) (i32.const 0)))
  (func (export "cycle") (param $n i32) (result i32)
    (table.set $g (i32.const 0) (ref.func $down))
    (table.set $g (i32.const 1) (ref.func $up))
    (call $down (local.get $n) (i32.const 0)))
)
