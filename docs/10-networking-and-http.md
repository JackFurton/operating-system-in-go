# Milestone 10: VirtIO Networking and Pure-Go TCP/IP + HTTP Server

Milestone 10 adds a VirtIO 1.2 network card driver and a bare-metal Ethernet, ARP, IPv4, ICMP, and TCP/HTTP stack written in Go.

## VirtIO-Net driver (`pkg/virtio/net.go`)

`virtio.InitNet()` discovers `virtio-net-device` (`DeviceID = 1`), negotiates `VIRTIO_NET_F_MAC` (bit 5), reads the 6-byte hardware MAC from config space, and configures two split virtqueues:
- Queue 0 (`rxq`): pre-populated with 16 device-writable 2048-byte DMA buffers (8 contiguous PMM pages).
- Queue 1 (`txq`): sends outgoing frames with the 12-byte VirtIO 1.0+ `virtio_net_hdr` prepended.

## Protocol stack (`pkg/net/stack.go`)

The `netd` kernel task polls `rxq` and dispatches packets upward:
- Ethernet (`0x0806` ARP, `0x0800` IPv4) on QEMU's user-mode SLIRP subnet (`10.0.2.15/24`, gateway `10.0.2.2`).
- ARP responder and 8-entry MAC cache so the guest resolves `10.0.2.2` and answers host/gateway ARP queries.
- IPv4 and ICMP Echo request/reply, powering `ping 10.0.2.2` from the GoOS shell with measured millisecond RTT.
- TCP state machine on port 80 (`SYN` -> `SYN+ACK` -> HTTP `GET` -> `PSH+ACK+FIN` -> `FIN/ACK`) with RFC 1071 IPv4 and TCP pseudo-header checksums.

## Accessing GoOS from your browser or curl

`Makefile` forwards `127.0.0.1:18080` on your Mac into port 80 inside GoOS (`hostfwd=tcp:127.0.0.1:18080-:80`). While `make run` is open:

```bash
curl http://127.0.0.1:18080/api/status
curl http://127.0.0.1:18080/proc/tasks
```

Or open `http://127.0.0.1:18080/` in a browser for the live HTML status page served directly out of bare-metal Go.
