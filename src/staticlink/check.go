//go:build releasecheck

package staticlink

import (
	"debug/elf"
	"debug/macho"
	"debug/pe"
	"errors"
	"fmt"
	"sort"
	"strings"
)

func Verify(goos, goarch, path string) ([]string, error) {
	if goos == "" || goarch == "" || path == "" {
		return nil, errors.New("target OS, architecture, and binary path are required")
	}
	var imports []string
	var err error
	switch goos {
	case "linux", "freebsd":
		imports, err = inspectELF(path, goos, goarch)
	case "darwin":
		imports, err = inspectMachO(path, goarch)
	case "windows":
		imports, err = inspectPE(path, goarch)
	default:
		return nil, fmt.Errorf("unsupported target OS %q", goos)
	}
	if err != nil {
		return nil, err
	}
	sort.Strings(imports)
	return imports, nil
}

func inspectELF(path, goos, goarch string) (imports []string, err error) {
	file, err := elf.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s/%s ELF binary: %w", goos, goarch, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close %s/%s ELF binary: %w", goos, goarch, closeErr)
		}
	}()
	wantMachine, err := elfMachine(goarch)
	if err != nil {
		return nil, err
	}
	if file.Machine != wantMachine {
		return nil, fmt.Errorf("%s binary has ELF machine %#x, want %#x", goos, file.Machine, wantMachine)
	}
	for _, header := range file.Progs {
		if header.Type == elf.PT_INTERP {
			return nil, fmt.Errorf("%s/%s binary has a dynamic ELF interpreter", goos, goarch)
		}
	}
	imports, err = file.ImportedLibraries()
	if err != nil {
		return nil, fmt.Errorf("read %s/%s ELF imports: %w", goos, goarch, err)
	}
	for _, dependency := range imports {
		if !allowedDependency(goos, dependency) {
			return nil, fmt.Errorf("%s/%s binary has unexpected dynamic dependency %q", goos, goarch, dependency)
		}
	}
	return imports, nil
}

func inspectMachO(path, goarch string) (imports []string, err error) {
	file, err := macho.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open darwin/%s Mach-O binary: %w", goarch, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close darwin/%s Mach-O binary: %w", goarch, closeErr)
		}
	}()
	wantCPU, err := machoCPU(goarch)
	if err != nil {
		return nil, err
	}
	if file.Cpu != wantCPU {
		return nil, fmt.Errorf("darwin binary has Mach-O CPU %#x, want %#x", file.Cpu, wantCPU)
	}
	imports, err = file.ImportedLibraries()
	if err != nil {
		return nil, fmt.Errorf("read darwin/%s Mach-O imports: %w", goarch, err)
	}
	for _, dependency := range imports {
		if !allowedDependency("darwin", dependency) {
			return nil, fmt.Errorf("darwin/%s binary has unexpected dynamic dependency %q", goarch, dependency)
		}
	}
	return imports, nil
}

func inspectPE(path, goarch string) (imports []string, err error) {
	file, err := pe.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open windows/%s PE binary: %w", goarch, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close windows/%s PE binary: %w", goarch, closeErr)
		}
	}()
	wantMachine, err := peMachine(goarch)
	if err != nil {
		return nil, err
	}
	if file.Machine != wantMachine {
		return nil, fmt.Errorf("windows binary has PE machine %#x, want %#x", file.Machine, wantMachine)
	}
	imports, err = file.ImportedLibraries()
	if err != nil {
		return nil, fmt.Errorf("read windows/%s PE imports: %w", goarch, err)
	}
	for _, dependency := range imports {
		if !allowedDependency("windows", dependency) {
			return nil, fmt.Errorf("windows/%s binary has unexpected DLL dependency %q", goarch, dependency)
		}
	}
	return imports, nil
}

func elfMachine(goarch string) (elf.Machine, error) {
	switch goarch {
	case "amd64":
		return elf.EM_X86_64, nil
	case "arm64":
		return elf.EM_AARCH64, nil
	default:
		return elf.EM_NONE, fmt.Errorf("unsupported ELF architecture %q", goarch)
	}
}

func machoCPU(goarch string) (macho.Cpu, error) {
	switch goarch {
	case "amd64":
		return macho.CpuAmd64, nil
	case "arm64":
		return macho.CpuArm64, nil
	default:
		return 0, fmt.Errorf("unsupported Mach-O architecture %q", goarch)
	}
}

func peMachine(goarch string) (uint16, error) {
	switch goarch {
	case "amd64":
		return pe.IMAGE_FILE_MACHINE_AMD64, nil
	case "arm64":
		return pe.IMAGE_FILE_MACHINE_ARM64, nil
	default:
		return 0, fmt.Errorf("unsupported PE architecture %q", goarch)
	}
}

func allowedDependency(goos, dependency string) bool {
	switch goos {
	case "linux":
		return dependency == "linux-vdso.so.1"
	case "freebsd":
		return false
	case "darwin":
		return strings.HasPrefix(dependency, "/System/Library/Frameworks/") ||
			strings.HasPrefix(dependency, "/System/Library/PrivateFrameworks/") ||
			strings.HasPrefix(dependency, "/usr/lib/")
	case "windows":
		return windowsSystemDLL[strings.ToLower(dependency)]
	default:
		return false
	}
}

var windowsSystemDLL = map[string]bool{
	"advapi32.dll": true, "bcrypt.dll": true, "comdlg32.dll": true, "crypt32.dll": true,
	"gdi32.dll": true, "iphlpapi.dll": true, "kernel32.dll": true, "ntdll.dll": true,
	"ole32.dll": true, "oleaut32.dll": true, "sechost.dll": true, "secur32.dll": true,
	"shell32.dll": true, "shlwapi.dll": true, "user32.dll": true, "version.dll": true,
	"winmm.dll": true, "ws2_32.dll": true,
}
