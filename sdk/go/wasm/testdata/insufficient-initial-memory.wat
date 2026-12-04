(module
  (memory (export "memory") 0)
  (data (i32.const 0) "ready")
  (func (export "alloc") (param i32) (result i32) i32.const 0)
  (func (export "transform") (param i32 i32) (result i64) i64.const 0))
