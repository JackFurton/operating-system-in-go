# GoOS — AArch64 Bare-Metal Operating System in Go

LLVM_BIN := /opt/homebrew/opt/llvm/bin
LLD_BIN  := /opt/homebrew/opt/lld/bin
export PATH := $(LLD_BIN):$(LLVM_BIN):$(PATH)

CLANG  := $(LLVM_BIN)/clang
TINYGO := tinygo
QEMU   := qemu-system-aarch64

BUILD_DIR := build
KERNEL_ELF := $(BUILD_DIR)/goos.elf

ASM_SRCS := $(wildcard kernel/arch/aarch64/*.S)
ASM_OBJS := $(patsubst kernel/arch/aarch64/%.S,$(BUILD_DIR)/arch/%.o,$(ASM_SRCS))

TARGET_JSON := targets/aarch64-virt.json

QEMU_FLAGS := -machine virt -cpu cortex-a53 -m 128M -nographic -no-reboot

.PHONY: all build run test clean

all: build

$(BUILD_DIR)/arch/%.o: kernel/arch/aarch64/%.S
	@mkdir -p $(dir $@)
	$(CLANG) --target=aarch64-unknown-none -mcpu=cortex-a53 -c $< -o $@

build: $(ASM_OBJS)
	@mkdir -p $(BUILD_DIR)
	$(TINYGO) build -target=$(TARGET_JSON) -o $(KERNEL_ELF) ./kernel

run: build
	$(QEMU) $(QEMU_FLAGS) -kernel $(KERNEL_ELF)

test: build
	./scripts/test_qemu.sh $(KERNEL_ELF)

clean:
	rm -rf $(BUILD_DIR)
