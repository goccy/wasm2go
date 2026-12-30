;; cg_elements.wat — element segments in each of their eight forms, table.init
;; and elem.drop, and what calls through a table reach after them. No other
;; instruction changes a table here.
(module
  (type $number (func (result i32)))
  (type $count (func (param i32 i32) (result i32)))
  (tag $thrown (param i32))

  (table $f 8 funcref)
  (table $g 4 funcref)
  (table $x 2 externref)

  ;; Active segments that write the same elements: the last one counts.
  (elem (i32.const 0) func $one $two $three $four)
  (elem (i32.const 0) funcref (ref.func $two) (ref.func $one) (ref.null func))
  (elem (table $g) (i32.const 1) func $three)
  (elem (table $g) (i32.const 2) funcref (ref.func $four) (ref.func $five))
  (elem $values (table $x) (i32.const 0) externref (ref.null extern))
  (elem $funcs func $one $two $three)
  (elem $exprs funcref (ref.func $four) (ref.null func) (ref.func $five))
  (elem $declared declare func $one $down)
  (elem $declaredExprs declare funcref (ref.func $four))
  (elem $empty func)
  (elem $later func $throws $down $up)

  (func $one (type $number) (i32.const 1))
  (func $two (type $number) (i32.const 2))
  (func $three (type $number) (i32.const 3))
  (func $four (type $number) (i32.const 4))
  (func $five (type $number) (i32.const 5))
  (func $throws (type $number) (throw $thrown (i32.const 6)))

  (func $call (export "call") (param i32) (result i32)
    (call_indirect $f (type $number) (local.get 0)))
  (func (export "callOther") (param i32) (result i32)
    (call_indirect $g (type $number) (local.get 0)))

  (func (export "initFuncs") (param i32 i32 i32)
    (table.init $f $funcs (local.get 0) (local.get 1) (local.get 2)))
  (func (export "initExprs") (param i32 i32 i32)
    (table.init $g $exprs (local.get 0) (local.get 1) (local.get 2)))
  (func (export "dropFuncs") (elem.drop $funcs))
  ;; Segments that have no elements after the instantiation
  (func (export "initActive") (param i32)
    (table.init $x $values (i32.const 0) (i32.const 0) (local.get 0)))
  (func (export "initDeclared") (param i32)
    (table.init $f $declared (i32.const 0) (i32.const 0) (local.get 0)))
  (func (export "initDeclaredExprs") (param i32)
    (table.init $f $declaredExprs (i32.const 0) (i32.const 0) (local.get 0)))
  (func (export "initEmpty") (param i32)
    (table.init $f $empty (i32.const 0) (i32.const 0) (local.get 0)))
  (func (export "dropOthers")
    (elem.drop $values) (elem.drop $declared) (elem.drop $declaredExprs) (elem.drop $empty))

  ;; the exception of a function that only table.init puts into the table
  (func (export "caught") (result i32)
    (table.init $f $later (i32.const 7) (i32.const 0) (i32.const 1))
    (try (result i32)
      (do (call $call (i32.const 7)))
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
    (table.init $g $later (i32.const 0) (i32.const 1) (i32.const 2))
    (call $down (local.get $n) (i32.const 0)))
)
