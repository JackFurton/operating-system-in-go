# GoOS: AArch64 Bare-Metal Operating System in Go

LLVM_BIN := /opt/homebrew/opt/llvm/bin
LLD_BIN  := /opt/homebrew/opt/lld/bin
export PATH := $(LLD_BIN):$(LLVM_BIN):$(PATH)

CLANG  := $(LLVM_BIN)/clang
TINYGO := tinygo
QEMU   := qemu-system-aarch64

BUILD_DIR  := build
KERNEL_ELF := $(BUILD_DIR)/goos.elf
DISK_IMG   := $(BUILD_DIR)/disk.img

ASM_SRCS := $(wildcard kernel/arch/aarch64/*.S)
ASM_OBJS := $(patsubst kernel/arch/aarch64/%.S,$(BUILD_DIR)/arch/%.o,$(ASM_SRCS))

TARGET_JSON := targets/aarch64-virt.json

QEMU_BASE_FLAGS := \
	-machine virt \
	-cpu cortex-a53 \
	-m 128M \
	-no-reboot \
	-global virtio-mmio.force-legacy=false \
	-drive if=none,file=$(DISK_IMG),format=raw,id=hd0 \
	-device virtio-blk-device,drive=hd0

QEMU_GUI_FLAGS := \
	-device ramfb \
	-device virtio-keyboard-device

.PHONY: all build disk run run-gui screenshot demo-gif test clean

all: build

$(BUILD_DIR)/arch/%.o: kernel/arch/aarch64/%.S
	@mkdir -p $(dir $@)
	$(CLANG) --target=aarch64-unknown-none -mcpu=cortex-a53 -c $< -o $@

$(DISK_IMG):
	@mkdir -p $(BUILD_DIR)
	dd if=/dev/zero of=$(DISK_IMG) bs=1024 count=4096 status=none

disk: $(DISK_IMG)

build: $(ASM_OBJS)
	@mkdir -p $(BUILD_DIR)
	$(TINYGO) build -target=$(TARGET_JSON) -o $(KERNEL_ELF) ./kernel

run: build $(DISK_IMG)
	$(QEMU) $(QEMU_BASE_FLAGS) -nographic -kernel $(KERNEL_ELF)

run-gui: build $(DISK_IMG)
	$(QEMU) $(QEMU_BASE_FLAGS) $(QEMU_GUI_FLAGS) -display cocoa -serial stdio -kernel $(KERNEL_ELF)

screenshot: build $(DISK_IMG)
	./scripts/capture_screenshot.sh $(KERNEL_ELF) $(DISK_IMG) docs/goos-desktop.png

demo-gif: build
	go run scripts/record_demo.go $(KERNEL_ELF) docs/goos-demo.gif

test: build
	./scripts/test_qemu.sh $(KERNEL_ELF)

clean:
	rm -rf $(BUILD_DIR)
