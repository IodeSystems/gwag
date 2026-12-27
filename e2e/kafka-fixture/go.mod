module github.com/iodesystems/gwag/v2/e2e/kafka-fixture

go 1.27.5

require (
	github.com/iodesystems/gwag/v2 v2.12.0
	github.com/iodesystems/gwag/v2/events/kafka v0.0.0
	github.com/twmb/franz-go v1.22.5
	google.golang.org/grpc v1.86.0
	google.golang.org/protobuf v1.36.12
)

require (
	github.com/bufbuild/protocompile v0.14.1 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/pierrec/lz4/v4 v4.2.0 // indirect
	github.com/twmb/franz-go/pkg/kadm v1.20.1 // indirect
	github.com/twmb/franz-go/pkg/kmsg v1.15.3 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261221170044-6871568f69e5 // indirect
)

replace github.com/iodesystems/gwag/v2 => ../..

replace github.com/iodesystems/gwag/v2/events/kafka => ../../events/kafka
