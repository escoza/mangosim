// Copyright (c) 2024 Yiling-J. All rights reserved.
// Copyright (c) 2023 Alexey Mayshev. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// mangosim build overlay (compat, reach fix G): the wasip1 definition of
// xruntime, whose upstream xruntime.go is out of the wasip1 build (the
// replaced file has //go:build !wasip1). Upstream derives CacheLineSize from
// golang.org/x/sys/cpu's CacheLinePad, and on wasm cpu_wasm.go makes that an
// empty struct (size 0), so the [CacheLineSize - 8]byte paddings in
// internal/{buffer,counter,rbmutex}.go overflow uintptr.
//
// 64 is the cache line upstream reports for x86-64 (cpu_x86.go) and loong64
// (cpu_loong64.go), the closest 64-bit architectures a wasip1 guest runs on
// the host for. The padding only prevents false sharing between fields; its
// exact value changes no result. CacheLineSize is mangosim's answer;
// Parallelism is upstream's, byte for byte.

//go:build wasip1

package xruntime

import "runtime"

// CacheLineSize is useful for preventing false sharing.
const CacheLineSize = 64

// Parallelism returns the maximum possible number of concurrently running goroutines.
func Parallelism() uint32 {
	maxProcs := uint32(runtime.GOMAXPROCS(0))
	numCPU := uint32(runtime.NumCPU())
	if maxProcs < numCPU {
		return maxProcs
	}
	return numCPU
}
