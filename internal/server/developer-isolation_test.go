package server

import (
	"slices"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/container"
)

func TestDeveloperContainerConfigIsolation(t *testing.T) {
	kata := container.RuntimeCapabilities{Backend: "docker", MicroVMRuntime: "io.containerd.kata.v2"}

	plain := developerContainerConfig(&service.DeveloperSpace{}, developerHome{}, kata)
	if plain.Runtime != "" || plain.DockerInside {
		t.Fatalf("a container space must not pick a runtime, got %+v", plain)
	}

	vm := developerContainerConfig(&service.DeveloperSpace{Config: service.DeveloperSpaceConfig{Isolation: "microvm"}}, developerHome{}, kata)
	if vm.Runtime != "io.containerd.kata.v2" || vm.DockerInside || vm.PidsLimit != 256 {
		t.Fatalf("microvm space: %+v", vm)
	}

	docker := developerContainerConfig(&service.DeveloperSpace{Config: service.DeveloperSpaceConfig{Isolation: "microvm", DockerInside: true}}, developerHome{}, kata)
	if !docker.DockerInside || docker.PidsLimit < 1024 {
		t.Fatalf("docker inside: %+v", docker)
	}

	// Without a VM runtime the space must not silently become a container.
	missing := developerContainerConfig(&service.DeveloperSpace{Config: service.DeveloperSpaceConfig{Isolation: "microvm", DockerInside: true}}, developerHome{}, container.RuntimeCapabilities{})
	if missing.Runtime != container.MissingVMRuntime {
		t.Fatalf("missing runtime must be marked, got %q", missing.Runtime)
	}

	withSysbox := container.RuntimeCapabilities{Backend: "docker", SysboxRuntime: container.SysboxRuntime}
	sysbox := developerContainerConfig(&service.DeveloperSpace{Config: service.DeveloperSpaceConfig{Isolation: "sysbox", DockerInside: true}}, developerHome{}, withSysbox)
	if sysbox.Runtime != container.SysboxRuntime || !sysbox.DockerInside || sysbox.PidsLimit < 1024 {
		t.Fatalf("sysbox space: %+v", sysbox)
	}
	// Sysbox chosen but only Kata available: still refuses, never swaps runtimes.
	noSysbox := developerContainerConfig(&service.DeveloperSpace{Config: service.DeveloperSpaceConfig{Isolation: "sysbox"}}, developerHome{}, kata)
	if noSysbox.Runtime != container.MissingSysboxRuntime {
		t.Fatalf("missing sysbox must be marked, got %q", noSysbox.Runtime)
	}
	if !slices.Equal(plain.CapAdd, container.PackageManagerCapabilities) {
		t.Fatal("container spaces keep the package-manager capabilities only")
	}
}

func TestDeveloperSpaceConfigValidation(t *testing.T) {
	for _, cfg := range []service.DeveloperSpaceConfig{
		{Isolation: "vm"},
		{DockerInside: true},
	} {
		if err := (service.DeveloperSpace{Config: cfg}).Validate(); err == nil {
			t.Fatalf("%+v must be refused", cfg)
		}
	}
	if err := (service.DeveloperSpace{Config: service.DeveloperSpaceConfig{Isolation: "microvm", DockerInside: true}}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (service.DeveloperSpace{Config: service.DeveloperSpaceConfig{Isolation: "sysbox", DockerInside: true}}).Validate(); err != nil {
		t.Fatal(err)
	}
}
