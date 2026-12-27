package a

import "math"

const zero = 0

const limit = 255

type small uint8

func f(u uint, b byte, s small, i8 int8, i32 int32, i int, i64 int64, p uintptr) {
	_ = u < 0                // want `no value of type uint is less than 0`
	_ = u >= 0               // want `every value of type uint is >= 0`
	_ = 0 > u                // want `no value of type uint is less than 0`
	_ = p < 0                // want `no value of type uintptr is less than 0`
	_ = b > math.MaxUint8    // want `no value of type byte is greater than math.MaxUint8`
	_ = b <= math.MaxUint8   // want `every value of type byte is <= math.MaxUint8`
	_ = s > math.MaxUint8    // want `no value of type`
	_ = i8 > math.MaxInt8    // want `no value of type int8 is greater than math.MaxInt8`
	_ = i8 < math.MinInt8    // want `no value of type int8 is less than math.MinInt8`
	_ = i32 > math.MaxInt32  // want `no value of type int32 is greater than math.MaxInt32`
	_ = i64 >= math.MinInt64 // want `every value of type int64 is >= math.MinInt64`
	_ = i32 > 2147483647     // want `no value of type int32 is greater than math.MaxInt32`
	_ = b <= 0xff            // want `every value of type byte is <= math.MaxUint8`
	_ = 0xff <= b
	_ = u <= 0
	_ = u > 0
	_ = u == 0
	_ = i < 0
	_ = i >= 0
	_ = b >= math.MaxUint8
	_ = u < zero
	_ = b > limit
	_ = i > math.MaxInt32
	_ = i > math.MaxInt
	_ = u > math.MaxUint32
}

func g[T ~uint | ~int](x T) bool { return x < 0 }
