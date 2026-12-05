// Package psci provides ARM Power State Coordination Interface (PSCI) calls
// and low-level AArch64 CPU inspection helpers.
package psci

const (
	// Standard ARM PSCI 0.2 function IDs (SMC32/HVC32 and SMC64/HVC64).
	fnSystemOff   uint64 = 0x84000008
	fnSystemReset uint64 = 0x84000009
	fnCPUOn64     uint64 = 0xC4000003
)

//export psciCall
func psciCall(fn, arg0, arg1, arg2 uint64) uint64

//export readCurrentEL
func readCurrentEL() uint64

//export readMIDR
func readMIDR() uint64

//export armGetSystemTick
func armGetSystemTick() uint64

//export readCNTFRQ
func readCNTFRQ() uint64

//export cpuWFI
func cpuWFI()

//export cpuDSB
func cpuDSB()

//export cpuISB
func cpuISB()

//export enableIRQs
func enableIRQs()

//export disableIRQs
func disableIRQs()

//export saveAndDisableIRQs
func saveAndDisableIRQs() uint64

//export restoreIRQs
func restoreIRQs(daif uint64)

// Shutdown powers off the virtual machine via PSCI SYSTEM_OFF.
func Shutdown() {
	psciCall(fnSystemOff, 0, 0, 0)
	for {
		cpuWFI()
	}
}

// Reboot resets the virtual machine via PSCI SYSTEM_RESET.
func Reboot() {
	psciCall(fnSystemReset, 0, 0, 0)
	for {
		cpuWFI()
	}
}

// CPUOn boots a secondary AArch64 core at entryAddr with contextID in x0.
// Returns 0 on success or a negative PSCI error code.
func CPUOn(mpidr, entryAddr, contextID uint64) int64 {
	return int64(psciCall(fnCPUOn64, mpidr, entryAddr, contextID))
}

// CurrentEL returns the current AArch64 Exception Level (0, 1, 2, or 3).
func CurrentEL() uint64 { return readCurrentEL() }

// MIDR returns the Main ID Register (MIDR_EL1).
func MIDR() uint64 { return readMIDR() }

// CounterTicks returns the current ARM architectural counter (CNTPCT_EL0).
func CounterTicks() uint64 { return armGetSystemTick() }

// CounterFreq returns the ARM architectural counter frequency in Hz (CNTFRQ_EL0).
func CounterFreq() uint64 { return readCNTFRQ() }

// WFI halts the CPU until the next interrupt.
func WFI() { cpuWFI() }

// DSB executes a full-system Data Synchronization Barrier.
func DSB() { cpuDSB() }

// ISB executes an Instruction Synchronization Barrier.
func ISB() { cpuISB() }

// EnableIRQs unmasks IRQ delivery to the CPU.
func EnableIRQs() { enableIRQs() }

// DisableIRQs masks IRQ delivery to the CPU.
func DisableIRQs() { disableIRQs() }

// SaveAndDisableIRQs masks IRQs and returns the prior DAIF state for RestoreIRQs.
func SaveAndDisableIRQs() uint64 { return saveAndDisableIRQs() }

// RestoreIRQs restores the DAIF interrupt mask saved by SaveAndDisableIRQs.
func RestoreIRQs(state uint64) { restoreIRQs(state) }
