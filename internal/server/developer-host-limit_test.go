package server

import (
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
)

func TestDeveloperContainerConfigHostLimits(t *testing.T) {
	tests := []struct {
		name       string
		cpu, mem   string
		wantCPU    string
		wantMemory string
	}{
		{name: "defaults", wantCPU: "2", wantMemory: "4g"},
		{name: "explicit", cpu: "4", mem: "8g", wantCPU: "4", wantMemory: "8g"},
		{name: "host", cpu: "host", mem: "HOST", wantCPU: "", wantMemory: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			space := &service.DeveloperSpace{CPULimit: tt.cpu, MemoryLimit: tt.mem}
			if err := space.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			cfg := developerContainerConfig(space, developerHome{}, container.RuntimeCapabilities{})
			if cfg.CPU != tt.wantCPU || cfg.Memory != tt.wantMemory {
				t.Fatalf("got cpu %q memory %q, want %q %q", cfg.CPU, cfg.Memory, tt.wantCPU, tt.wantMemory)
			}
		})
	}
	if err := (service.DeveloperSpace{CPULimit: "hosts"}).Validate(); err == nil {
		t.Fatal("an unknown word must be refused")
	}
}
