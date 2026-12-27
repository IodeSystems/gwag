module github.com/iodesystems/gwag/v2/events/kafka

go 1.27.5

require (
	github.com/iodesystems/gwag/v2 v2.12.0
	github.com/twmb/franz-go v1.22.5
	github.com/twmb/franz-go/pkg/kadm v1.20.1
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/bufbuild/protocompile v0.14.1 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/pierrec/lz4/v4 v4.2.0 // indirect
	github.com/twmb/franz-go/pkg/kmsg v1.15.3 // indirect
	golang.org/x/sync v0.25.0 // indirect
)

replace github.com/iodesystems/gwag/v2 => ../..
