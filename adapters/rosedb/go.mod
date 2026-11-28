module rosedbadapter

go 1.27.3

require (
	github.com/rosedblabs/rosedb/v2 v2.4.1-0.20261106074722-ebb22b66d74d
	go.escoza.com/mangosim v0.0.0
)

require (
	github.com/anishathalye/porcupine v1.3.1 // indirect
	github.com/bwmarrin/snowflake v0.3.0 // indirect
	github.com/gofrs/flock v0.8.1 // indirect
	github.com/google/btree v1.1.2 // indirect
	github.com/robfig/cron/v3 v3.0.0 // indirect
	github.com/rosedblabs/wal v1.3.8 // indirect
	github.com/tetratelabs/wazero v1.12.0 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/sys v0.48.0 // indirect
)

replace go.escoza.com/mangosim => ../../

replace github.com/gofrs/flock => ./flockstub
