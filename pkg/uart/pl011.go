// Package uart implements a bare-metal ARM PrimeCell PL011 UART driver
// for QEMU's AArch64 `virt` machine (MMIO base 0x0900_0000).
package uart

import (
	"runtime/volatile"
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/psci"
)

const rxBufSize = 256

var (
	rxBuf      [rxBufSize]byte
	rxHead     uint32
	rxTail     uint32
	rxIRQCount uint64
	rxIRQOn    bool
)

const (
	// BaseAddr is the physical MMIO address of PL011 UART0 on QEMU `virt`.
	BaseAddr uintptr = 0x09000000

	// Register offsets from BaseAddr (ARM DDI 0183G).
	regDR   = 0x000 // Data Register (TX/RX)
	regFR   = 0x018 // Flag Register
	regIBRD = 0x024 // Integer Baud Rate Divisor
	regFBRD = 0x028 // Fractional Baud Rate Divisor
	regLCRH = 0x02C // Line Control Register
	regCR   = 0x030 // Control Register
	regIFLS = 0x034 // Interrupt FIFO Level Select
	regIMSC = 0x038 // Interrupt Mask Set/Clear
	regMIS  = 0x040 // Masked Interrupt Status
	regICR  = 0x044 // Interrupt Clear Register

	// Flag Register bits.
	frTXFF = 1 << 5 // Transmit FIFO full
	frRXFE = 1 << 4 // Receive FIFO empty
	frBUSY = 1 << 3 // UART busy transmitting

	// Line Control Register bits.
	lcrhFEN  = 1 << 4 // Enable FIFOs
	lcrhWLEN = 3 << 5 // 8-bit word length

	// Control Register bits.
	crUARTEN = 1 << 0 // UART enable
	crTXE    = 1 << 8 // Transmit enable
	crRXE    = 1 << 9 // Receive enable

	// Interrupt bits.
	intRXIM = 1 << 4 // Receive interrupt
	intRTIM = 1 << 6 // Receive timeout interrupt
)

func reg32(offset uintptr) *volatile.Register32 {
	return (*volatile.Register32)(unsafe.Pointer(BaseAddr + offset))
}

// Init configures PL011 UART0 for 115200 8N1 with FIFOs enabled.
func Init() {
	// Disable UART while reconfiguring.
	reg32(regCR).Set(0)

	// Clear any pending interrupts.
	reg32(regICR).Set(0x7FF)

	// Configure 115200 baud assuming 24 MHz UARTCLK:
	// Divisor = 24_000_000 / (16 * 115200) = 13.0208 -> IBRD=13, FBRD=1
	reg32(regIBRD).Set(13)
	reg32(regFBRD).Set(1)

	// 8-bit words, FIFO enabled, 1 stop bit, no parity.
	reg32(regLCRH).Set(lcrhWLEN | lcrhFEN)

	// Mask all interrupts initially (Milestone 2 enables RX interrupts).
	reg32(regIMSC).Set(0)

	// Enable UART, TX, and RX.
	reg32(regCR).Set(crUARTEN | crTXE | crRXE)
}

// PutChar writes a single byte to the UART, translating '\n' to "\r\n".
func PutChar(c byte) {
	if c == '\n' {
		PutRaw('\r')
	}
	PutRaw(c)
}

// PutRaw writes a single raw byte to the UART TX FIFO (blocking if full).
func PutRaw(c byte) {
	for reg32(regFR).Get()&frTXFF != 0 {
	}
	reg32(regDR).Set(uint32(c))
}

// WriteString writes an entire string to the UART.
func WriteString(s string) {
	for i := 0; i < len(s); i++ {
		PutChar(s[i])
	}
}

// WriteBytes writes a byte slice to the UART.
func WriteBytes(b []byte) {
	for _, c := range b {
		PutChar(c)
	}
}

// HasData reports whether at least one byte is waiting in the RX FIFO.
func HasData() bool {
	return reg32(regFR).Get()&frRXFE == 0
}

// TryGetChar reads a byte from the RX FIFO if available.
func TryGetChar() (byte, bool) {
	if !HasData() {
		return 0, false
	}
	return byte(reg32(regDR).Get() & 0xFF), true
}

// GetChar blocks until a byte is received from the UART.
func GetChar() byte {
	for !HasData() {
	}
	return byte(reg32(regDR).Get() & 0xFF)
}

// Flush waits until the UART transmitter finishes shifting out all bytes.
func Flush() {
	for reg32(regFR).Get()&frBUSY != 0 {
	}
}

// EnableRXInterrupt enables the PL011 receive and receive-timeout interrupts.
func EnableRXInterrupt() {
	reg32(regICR).Set(0x7FF)
	reg32(regIMSC).Set(intRXIM | intRTIM)
	rxIRQOn = true
}

// ClearInterrupts acknowledges all pending PL011 interrupts.
func ClearInterrupts() {
	status := reg32(regMIS).Get()
	reg32(regICR).Set(status)
}

// HandleIRQ drains the hardware RX FIFO into the kernel ring buffer.
func HandleIRQ() {
	rxIRQCount++
	for HasData() {
		c := byte(reg32(regDR).Get() & 0xFF)
		next := (rxHead + 1) % rxBufSize
		if next != rxTail {
			rxBuf[rxHead] = c
			rxHead = next
		}
	}
	ClearInterrupts()
}

// RXIRQCount returns the number of UART receive interrupts handled.
func RXIRQCount() uint64 {
	return rxIRQCount
}

// Buffered returns the number of unread bytes waiting in the RX ring buffer.
func Buffered() int {
	state := psci.SaveAndDisableIRQs()
	n := int((rxHead + rxBufSize - rxTail) % rxBufSize)
	psci.RestoreIRQs(state)
	return n
}

// TryReadChar pops a byte from the RX ring buffer (or polls hardware if IRQ mode is off).
func TryReadChar() (byte, bool) {
	if !rxIRQOn {
		return TryGetChar()
	}
	state := psci.SaveAndDisableIRQs()
	if rxHead == rxTail {
		// Also drain hardware FIFO in case a byte arrived before the interrupt fired.
		if HasData() {
			c := byte(reg32(regDR).Get() & 0xFF)
			psci.RestoreIRQs(state)
			return c, true
		}
		psci.RestoreIRQs(state)
		return 0, false
	}
	c := rxBuf[rxTail]
	rxTail = (rxTail + 1) % rxBufSize
	psci.RestoreIRQs(state)
	return c, true
}

// ReadChar blocks using WFI until a byte arrives over UART.
func ReadChar() byte {
	for {
		if c, ok := TryReadChar(); ok {
			return c
		}
		if rxIRQOn {
			psci.WFI()
		}
	}
}
