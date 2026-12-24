// Package procfs exposes live kernel telemetry under /proc as read-only files
// (similar to Linux's procfs): /proc/version, /proc/uptime, /proc/meminfo, /proc/tasks.
package procfs

import (
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
	"github.com/JackFurton/operating-system-in-go/pkg/sched"
	"github.com/JackFurton/operating-system-in-go/pkg/smp"
	"github.com/JackFurton/operating-system-in-go/pkg/timer"
	"github.com/JackFurton/operating-system-in-go/pkg/vfs"
)

// FS implements vfs.Filesystem for /proc.
type FS struct {
	Version string
}

// New creates a new /proc pseudo-filesystem reporting the given OS version string.
func New(version string) *FS {
	return &FS{Version: version}
}

func (p *FS) Name() string { return "procfs" }

var procFiles = []string{"version", "uptime", "meminfo", "tasks", "cpuinfo"}

func (p *FS) List(path string) ([]vfs.Entry, error) {
	if path != "/" {
		return nil, vfs.ErrNotDir
	}
	var out []vfs.Entry
	for _, name := range procFiles {
		data, _ := p.generate(name)
		out = append(out, vfs.Entry{
			Name: name,
			Type: vfs.TypeFile,
			Size: uint32(len(data)),
		})
	}
	return out, nil
}

func (p *FS) Stat(path string) (vfs.Entry, error) {
	if path == "/" {
		return vfs.Entry{Name: "proc", Type: vfs.TypeDir}, nil
	}
	name := path[1:]
	data, ok := p.generate(name)
	if !ok {
		return vfs.Entry{}, vfs.ErrNotFound
	}
	return vfs.Entry{Name: name, Type: vfs.TypeFile, Size: uint32(len(data))}, nil
}

func (p *FS) ReadFile(path string) ([]byte, error) {
	if path == "/" {
		return nil, vfs.ErrIsDir
	}
	data, ok := p.generate(path[1:])
	if !ok {
		return nil, vfs.ErrNotFound
	}
	return data, nil
}

func (p *FS) WriteFile(path string, data []byte) error { return vfs.ErrReadOnly }
func (p *FS) Mkdir(path string) error                  { return vfs.ErrReadOnly }
func (p *FS) Remove(path string) error                 { return vfs.ErrReadOnly }

func (p *FS) generate(name string) ([]byte, bool) {
	switch name {
	case "version":
		return []byte("GoOS " + p.Version + " (AArch64 bare-metal, TinyGo)\n"), true
	case "uptime":
		ms := timer.UptimeMs()
		ticks := timer.Ticks()
		s := "uptime_ms: " + u64Str(ms) + "\n" +
			"ticks: " + u64Str(ticks) + "\n" +
			"tick_hz: " + u64Str(timer.TickHz) + "\n"
		return []byte(s), true
	case "meminfo":
		pm := mm.Stats()
		hp := mm.GetHeapStats()
		goUsed, goCap, goChunks := mm.GoHeapStats()
		mmuStr := "off"
		if mm.MMUEnabled() {
			mmuStr = "on"
		}
		s := "pmm_total_kib: " + u64Str(pm.TotalPages*4) + "\n" +
			"pmm_used_kib: " + u64Str(pm.UsedPages*4) + "\n" +
			"pmm_free_kib: " + u64Str(pm.FreePages*4) + "\n" +
			"heap_total_bytes: " + u64Str(hp.TotalBytes) + "\n" +
			"heap_used_bytes: " + u64Str(hp.UsedBytes) + "\n" +
			"heap_free_bytes: " + u64Str(hp.FreeBytes) + "\n" +
			"go_heap_used: " + u64Str(goUsed) + "\n" +
			"go_heap_cap: " + u64Str(goCap) + "\n" +
			"go_heap_chunks: " + u64Str(goChunks) + "\n" +
			"mmu: " + mmuStr + "\n"
		return []byte(s), true
	case "tasks":
		list := sched.Tasks()
		s := "TID  NAME         STATE     TICKS  SWITCHES\n"
		for _, t := range list {
			s += padRight(u64Str(uint64(t.ID)), 5) +
				padRight(t.Name, 13) +
				padRight(t.State.String(), 10) +
				padRight(u64Str(t.TicksRun), 7) +
				u64Str(t.Switches) + "\n"
		}
		return []byte(s), true
	case "cpuinfo":
		snap := smp.Snapshot()
		s := "CPU  STATE    MMU  TICKS    SWITCHES  SCHED_RUNS  JOBS  LAST_PRIMES\n"
		for i := 0; i < smp.MaxCores; i++ {
			st := "OFFLINE"
			if snap[i].Online != 0 {
				st = "ONLINE"
			}
			mmu := "off"
			if snap[i].MMUOn != 0 {
				mmu = "on"
			}
			s += padRight(u64Str(uint64(i)), 5) +
				padRight(st, 9) +
				padRight(mmu, 5) +
				padRight(u64Str(snap[i].Ticks), 9) +
				padRight(u64Str(snap[i].Switches), 10) +
				padRight(u64Str(snap[i].SchedRuns), 12) +
				padRight(u64Str(snap[i].JobsDone), 6) +
				u64Str(snap[i].LastPrimes) + "\n"
		}
		return []byte(s), true
	default:
		return nil, false
	}
}

func u64Str(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func padRight(s string, width int) string {
	for len(s) < width {
		s += " "
	}
	return s
}
