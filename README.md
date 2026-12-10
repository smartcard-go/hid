# smartcard-go/hid

Pure-Go (`CGO_ENABLED=0`) cross-platform USB HID device enumeration and packet
I/O library for Linux (`hidraw`), macOS (`IOKit` via `purego`), and Windows
(`hid.dll` / `setupapi.dll`), with an in-memory `hidtest` harness.

Designed as the zero-cgo USB HID transport layer for [`smartcard-go/ctap`](https://github.com/smartcard-go/ctap)
and [`smartcard-go/fido2`](https://github.com/smartcard-go/fido2), mirroring the
architecture of [`smartcard-go/pcsc`](https://github.com/smartcard-go/pcsc).

## Quick Example

```go
devs, err := hid.EnumerateFIDO()
if err != nil { ... }
dev, err := hid.Open(devs[0].Path)
if err != nil { ... }
defer dev.Close()
```
