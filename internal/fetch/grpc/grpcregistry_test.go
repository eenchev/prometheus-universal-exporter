package grpc

import (
	"fmt"
	"runtime/debug"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/testutil/alloctest"
	"google.golang.org/protobuf/types/descriptorpb"
)

// chainOf is n files, each importing the next and using its message.
func chainOf(n int) []*descriptorpb.FileDescriptorProto {
	protos := make([]*descriptorpb.FileDescriptorProto, n)
	for i := range protos {
		protos[i] = &descriptorpb.FileDescriptorProto{Name: new(fmt.Sprintf("f%d.proto", i)), Package: new("p")}
		if i+1 < n {
			protos[i].Dependency = []string{fmt.Sprintf("f%d.proto", i+1)}
		}
	}
	return protos
}

// A chain of imports as long as a reflection service may make it is
// registered with no frame of the stack per file: with the stack held to
// 1 MiB, which a frame per file of the chain passes many times over, the
// chain is registered, and every file of it.
func TestARegistryOfALongImportChainUsesNoStackPerFile(t *testing.T) {
	n := alloctest.UnlessRaced(50_000, 20_000)
	protos := chainOf(n)
	before := debug.SetMaxStack(1 << 20)
	files, err := registryOf(protos)
	debug.SetMaxStack(before)
	if err != nil {
		t.Fatal(err)
	}
	if got := files.NumFiles(); got != n {
		t.Fatalf("%d files registered, want %d", got, n)
	}
}
