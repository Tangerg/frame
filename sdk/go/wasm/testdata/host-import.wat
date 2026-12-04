(module
  (import "environment" "read" (func $read))
  (memory (export "memory") 1)
  (func (export "alloc") (param i32) (result i32) i32.const 0)
  (func (export "transform") (param i32 i32) (result i64)
    (call $read)
    i64.const 0))
