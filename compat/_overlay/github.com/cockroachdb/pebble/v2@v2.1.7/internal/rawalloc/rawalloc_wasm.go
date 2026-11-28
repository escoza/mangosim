// Copyright 2014 The Cockroach Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or
// implied. See the License for the specific language governing
// permissions and limitations under the License.

// mangosim build overlay (compat): rawalloc_64bit.go's arch list lacks
// wasm, whose linear memory is at most 4 GiB; the bound is 2 GiB, as in the
// bbolt overlay's MaxAllocSize.

//go:build wasm

package rawalloc

const (
	maxArrayLen = 1<<31 - 1
)
