// Package userbin embeds the compiled AArch64 ELF64 user programs and installs
// them into /bin on GoFS during boot.
package userbin

import (
	_ "embed"

	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

//go:embed bin/hello.elf
var helloELF []byte

//go:embed bin/fib.elf
var fibELF []byte

//go:embed bin/fault.elf
var faultELF []byte

// Install writes the bundled EL0 ELF64 user binaries into /bin on the VFS.
func Install() {
	_ = vfs.Mkdir("/bin")
	_ = vfs.WriteFile("/bin/hello", helloELF)
	_ = vfs.WriteFile("/bin/fib", fibELF)
	_ = vfs.WriteFile("/bin/fault", faultELF)
}
