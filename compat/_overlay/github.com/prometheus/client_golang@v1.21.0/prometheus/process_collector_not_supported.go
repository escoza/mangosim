// Copyright 2023 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// mangosim build overlay (compat, reach fix F): client_golang v1.21.0's own
// wasip1 file, process_collector_wasip1_js.go, is kept out of wasip1 builds
// by its _js file-name suffix (it asks for GOARCH=js), so canCollectProcess,
// processCollect and describe have no definition and process_collector.go
// does not build. This file is v1.21.1's process_collector_not_supported.go,
// byte for byte below this comment (v1.21.1 renamed the file, whose name
// carries no suffix; the entry pins the v1.21.0 file it mirrors). It is
// upstream's answer for a platform that collects no process metrics:
// canCollectProcess is false, Collect and Describe stay empty, and with
// ReportErrors the collector reports "process metrics not supported on this
// platform" as an invalid metric.

//go:build wasip1 || js || ios
// +build wasip1 js ios

package prometheus

func canCollectProcess() bool {
	return false
}

func (c *processCollector) processCollect(ch chan<- Metric) {
	c.errorCollectFn(ch)
}

// describe returns all descriptions of the collector for wasip1 and js.
// Ensure that this list of descriptors is kept in sync with the metrics collected
// in the processCollect method. Any changes to the metrics in processCollect
// (such as adding or removing metrics) should be reflected in this list of descriptors.
func (c *processCollector) describe(ch chan<- *Desc) {
	c.errorDescribeFn(ch)
}
