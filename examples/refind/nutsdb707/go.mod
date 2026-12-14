module nutsdb707

go 1.27.3

require (
	github.com/nutsdb/nutsdb v1.2.0
	go.escoza.com/mangosim v0.0.0
)

require (
	github.com/RussellLuo/timingwheel v0.0.0-20220218152713-54845bda3108 // indirect
	github.com/bwmarrin/snowflake v0.3.0 // indirect
	github.com/edsrzf/mmap-go v1.2.0 // indirect
	github.com/gofrs/flock v0.13.0 // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/tidwall/btree v1.8.1 // indirect
	github.com/xujiajun/utils v0.0.0-20220904132955-5f7c5b914235 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/sys v0.48.0 // indirect
)

replace go.escoza.com/mangosim => ../../..

// gofrs/flock has no wasip1 build; the adapter's stand-in grants the lock in memory.
replace github.com/gofrs/flock => ../../../adapters/nutsdb/flockstub

// Switch between the fixed release (after build, active by default) and the
// buggy commit from nutsdb/nutsdb#707 by toggling the replace lines below.
// First fixing commit: v1.1.1-0.20261128161141-fcd347e9100f (released in v1.2.0).
replace github.com/nutsdb/nutsdb => github.com/nutsdb/nutsdb v1.2.0

// replace github.com/nutsdb/nutsdb => github.com/nutsdb/nutsdb v1.1.1-0.20261003025722-a74d70d521f7
