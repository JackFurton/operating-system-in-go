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

//go:embed bin/ucat.elf
var ucatELF []byte

//go:embed bin/uls.elf
var ulsELF []byte

//go:embed bin/uwc.elf
var uwcELF []byte

//go:embed bin/ugrep.elf
var ugrepELF []byte

//go:embed bin/sysinfo.elf
var sysinfoELF []byte

//go:embed bin/httpget.elf
var httpgetELF []byte

//go:embed bin/proctest.elf
var proctestELF []byte

//go:embed bin/ush.elf
var ushELF []byte

//go:embed bin/netcat.elf
var netcatELF []byte

// Install writes the bundled EL0 ELF64 user binaries into /bin on the VFS.
func Install() {
	_ = vfs.Mkdir("/bin")
	_ = vfs.Mkdir("/tmp")
	_ = vfs.WriteFile("/bin/hello", helloELF)
	_ = vfs.WriteFile("/bin/fib", fibELF)
	_ = vfs.WriteFile("/bin/fault", faultELF)
	_ = vfs.WriteFile("/bin/ucat", ucatELF)
	_ = vfs.WriteFile("/bin/uls", ulsELF)
	_ = vfs.WriteFile("/bin/uwc", uwcELF)
	_ = vfs.WriteFile("/bin/ugrep", ugrepELF)
	_ = vfs.WriteFile("/bin/sysinfo", sysinfoELF)
	_ = vfs.WriteFile("/bin/httpget", httpgetELF)
	_ = vfs.WriteFile("/bin/proctest", proctestELF)
	_ = vfs.WriteFile("/bin/ush", ushELF)
	_ = vfs.WriteFile("/bin/netcat", netcatELF)
}
