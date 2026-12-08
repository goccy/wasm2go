;; cg_imported_memory.wat — the module's memory is an import, declared
;; before a function import, as a module linked with --import-memory or a
;; threaded one has it. The embedder backs the memory; the active data
;; segment is written into it at instantiation, and the code addresses it
;; like a defined memory.
;;
;; The exports "x_y" and "__x_y" mangle to one Go name: a module that
;; exports every symbol can only be translated with an entry-export list
;; that leaves at most one of such a pair callable.
(module
  (import "env" "memory" (memory 1 4))
  (import "host" "add" (func $add (param i32 i32) (result i32)))

  (data (i32.const 16) "\2a\00\00\00")

  (func (export "load") (result i32)
    (i32.load (i32.const 16)))

  (func (export "pages") (result i32)
    (memory.size))

  ;; 42 + 1 through the function import that follows the memory import
  (func (export "sum") (result i32)
    (call $add (i32.load (i32.const 16)) (i32.const 1)))

  ;; a data symbol's address, as a linker exports it
  (global (export "word_addr") i32 (i32.const 16))
  (global $counter (export "counter") (mut i64) (i64.const 7))
  (func (export "bump") (global.set $counter (i64.add (global.get $counter) (i64.const 1))))

  (func (export "x_y") (result i32) (i32.const 1))
  (func (export "__x_y") (result i32) (i32.const 2))
)
