(module
  (memory (export "memory") 1)
  (func (export "alloc") (param i32) (result i32)
    i32.const 0)
  (func (export "transform") (param $offset i32) (param $length i32) (result i64)
    (local $index i32) (local $byte i32)
    (local.set $index (local.get $offset))
    (block $done
      (loop $next
        (br_if $done (i32.eq (local.get $index) (i32.add (local.get $offset) (local.get $length))))
        (local.set $byte (i32.load8_u (local.get $index)))
        (if (i32.and (i32.ge_u (local.get $byte) (i32.const 65)) (i32.le_u (local.get $byte) (i32.const 90)))
          (then (i32.store8 (local.get $index) (i32.add (local.get $byte) (i32.const 32)))))
        (local.set $index (i32.add (local.get $index) (i32.const 1)))
        (br $next)))
    (i64.or (i64.shl (i64.extend_i32_u (local.get $offset)) (i64.const 32))
            (i64.extend_i32_u (local.get $length)))))
