# GoOS: AArch64 Bare-Metal Operating System in Go

LLVM_BIN := /opt/homebrew/opt/llvm/bin
LLD_BIN  := /opt/homebrew/opt/lld/bin
export PATH := $(LLD_BIN):$(LLVM_BIN):$(PATH)

CLANG  := $(LLVM_BIN)/clang
LD     := $(LLD_BIN)/ld.lld
TINYGO := tinygo
QEMU   := qemu-system-aarch64

BUILD_DIR  := build
KERNEL_ELF := $(BUILD_DIR)/goos.elf
DISK_IMG   := $(BUILD_DIR)/disk.img

ASM_SRCS := $(wildcard kernel/arch/aarch64/*.S)
ASM_OBJS := $(patsubst kernel/arch/aarch64/%.S,$(BUILD_DIR)/arch/%.o,$(ASM_SRCS))

USER_PROGS := hello fib fault ucat uls uwc ugrep sysinfo httpget proctest ush netcat
USER_ELFS  := $(patsubst %,pkg/userbin/bin/%.elf,$(USER_PROGS))

TARGET_JSON := targets/aarch64-virt.json

QEMU_BASE_FLAGS := \
	-machine virt \
	-cpu cortex-a53 \
	-smp 4 \
	-m 128M \
	-no-reboot \
	-global virtio-mmio.force-legacy=false \
	-drive if=none,file=$(DISK_IMG),format=raw,id=hd0 \
	-device virtio-blk-device,drive=hd0 \
	-netdev user,id=net0,hostfwd=tcp:127.0.0.1:18080-:80 \
	-device virtio-net-device,netdev=net0

QEMU_GUI_FLAGS := \
	-device ramfb \
	-device virtio-keyboard-device \
	-device virtio-tablet-device

.PHONY: all build disk run run-gui screenshot demo-gif demo-gifs test clean

all: build

$(BUILD_DIR)/arch/%.o: kernel/arch/aarch64/%.S
	@mkdir -p $(dir $@)
	$(CLANG) --target=aarch64-unknown-none -mcpu=cortex-a53 -c $< -o $@

pkg/userbin/bin/%.elf: user/%.c user/lib.h user/user.ld
	@mkdir -p $(dir $@) $(BUILD_DIR)/user
	$(CLANG) --target=aarch64-unknown-none -mcpu=cortex-a53 -O2 -ffreestanding -nostdlib -fno-pie -fno-stack-protector -c $< -o $(BUILD_DIR)/user/$*.o
	$(LD) -T user/user.ld -z max-page-size=4096 --gc-sections -nostdlib $(BUILD_DIR)/user/$*.o -o $@

$(DISK_IMG):
	@mkdir -p $(BUILD_DIR)
	dd if=/dev/zero of=$(DISK_IMG) bs=1024 count=4096 status=none

disk: $(DISK_IMG)

build: $(ASM_OBJS) $(USER_ELFS)
	@mkdir -p $(BUILD_DIR)
	$(TINYGO) build -target=$(TARGET_JSON) -o $(KERNEL_ELF) ./kernel

run: build $(DISK_IMG)
	$(QEMU) $(QEMU_BASE_FLAGS) -nographic -kernel $(KERNEL_ELF)

run-gui: build $(DISK_IMG)
	$(QEMU) $(QEMU_BASE_FLAGS) $(QEMU_GUI_FLAGS) -display cocoa -serial stdio -kernel $(KERNEL_ELF)

screenshot: build $(DISK_IMG)
	./scripts/capture_screenshot.sh $(KERNEL_ELF) $(DISK_IMG) docs/goos-desktop.png

demo-gif: build
	go run scripts/record_demo.go all $(KERNEL_ELF) docs/goos-demo.gif

demo-gifs: build
	go run scripts/record_demo.go all $(KERNEL_ELF) docs/goos-demo.gif
	go run scripts/record_demo.go terminal $(KERNEL_ELF) docs/demo-terminal.gif
	go run scripts/record_demo.go snake $(KERNEL_ELF) docs/demo-snake.gif
	go run scripts/record_demo.go life $(KERNEL_ELF) docs/demo-life.gif

test: build
	./scripts/test_qemu.sh $(KERNEL_ELF)

clean:
	rm -rf $(BUILD_DIR)
