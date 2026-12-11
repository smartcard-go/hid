// Package hid provides pure-Go (CGO_ENABLED=0) cross-platform USB HID device
// enumeration and report packet I/O on Linux (hidraw), macOS (IOKit via purego),
// and Windows (hid.dll / setupapi.dll), with an in-memory test harness in
// github.com/smartcard-go/hid/hidtest.
package hid

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Standard USB HID Usage Page and Usage values (USB HID / CTAPHID).
const (
	UsagePageGenericDesktop uint16 = 0x01
	UsageKeyboard           uint16 = 0x06

	UsagePageFIDO uint16 = 0xF1D0
	UsageFIDO     uint16 = 0x01
)

var (
	// ErrNotFound is returned when a requested HID device path does not exist.
	ErrNotFound = errors.New("hid: device not found")

	// ErrClosed is returned when reading from or writing to a closed Device.
	ErrClosed = errors.New("hid: device closed")

	// ErrPermission is returned when the OS denies access to the HID device
	// (for example missing udev rules on Linux or Input Monitoring permission on macOS).
	ErrPermission = errors.New("hid: permission denied")

	// ErrUnsupported is returned on platforms without a native HID backend.
	ErrUnsupported = errors.New("hid: unsupported platform")
)

// DeviceInfo describes an attached USB HID interface.
type DeviceInfo struct {
	Path             string `json:"path"`
	VendorID         uint16 `json:"vendor_id"`
	ProductID        uint16 `json:"product_id"`
	UsagePage        uint16 `json:"usage_page"`
	Usage            uint16 `json:"usage"`
	Manufacturer     string `json:"manufacturer,omitempty"`
	Product          string `json:"product,omitempty"`
	Serial           string `json:"serial,omitempty"`
	InputReportLen   int    `json:"input_report_len"`
	OutputReportLen  int    `json:"output_report_len"`
	FeatureReportLen int    `json:"feature_report_len,omitempty"`
	HasReportIDs     bool   `json:"has_report_ids,omitempty"`
}

// IsFIDO reports whether d advertises the FIDO Alliance HID Usage Page (0xF1D0)
// and Usage (0x01).
func (d DeviceInfo) IsFIDO() bool {
	return d.UsagePage == UsagePageFIDO && d.Usage == UsageFIDO
}

// IsKeyboard reports whether d advertises the Generic Desktop Keyboard HID
// Usage Page (0x01) and Usage (0x06).
func (d DeviceInfo) IsKeyboard() bool {
	return d.UsagePage == UsagePageGenericDesktop && d.Usage == UsageKeyboard
}

// String returns a concise human-readable description of d.
func (d DeviceInfo) String() string {
	name := d.Product
	if name == "" {
		name = d.Path
	}
	return fmt.Sprintf("%s (%04x:%04x)", name, d.VendorID, d.ProductID)
}

// Device is an open USB HID device supporting context-aware packet reads and writes.
// Packets passed to Write and returned by Read exclude the synthetic 0x00 report ID
// byte when Info().HasReportIDs is false (matching CTAPHID's 64-byte packets).
type Device interface {
	Info() DeviceInfo
	Read(ctx context.Context, buf []byte) (int, error)
	Write(ctx context.Context, report []byte) (int, error)
	Close() error
}

// FeatureReportDevice is an optional extension of [Device] for USB HID devices
// that exchange synchronous HID Feature Reports (such as YubiKey OTP over USB HID).
// Callers must place the HID Report ID in byte 0 of buf/report (0x00 for devices
// without numbered reports).
type FeatureReportDevice interface {
	Device
	GetFeatureReport(buf []byte) (int, error)
	SendFeatureReport(report []byte) (int, error)
}

// Backend implements OS-specific HID enumeration and opening.
// Custom backends (such as hidtest) can be installed via [SetDefaultBackend].
type Backend interface {
	Enumerate() ([]DeviceInfo, error)
	Open(path string) (Device, error)
}

var (
	backendMu      sync.RWMutex
	defaultBackend Backend = osBackend{}
)

// SetDefaultBackend replaces the package-level HID backend and returns the
// previous backend for restoration (intended for testing via hidtest.Use).
func SetDefaultBackend(b Backend) Backend {
	backendMu.Lock()
	defer backendMu.Unlock()
	prev := defaultBackend
	if b == nil {
		defaultBackend = osBackend{}
	} else {
		defaultBackend = b
	}
	return prev
}

func currentBackend() Backend {
	backendMu.RLock()
	defer backendMu.RUnlock()
	return defaultBackend
}

// Enumerate lists all attached USB HID devices matching filter (or all devices
// when filter is nil).
func Enumerate(filter func(DeviceInfo) bool) ([]DeviceInfo, error) {
	all, err := currentBackend().Enumerate()
	if err != nil {
		return nil, err
	}
	if filter == nil {
		return all, nil
	}
	out := make([]DeviceInfo, 0, len(all))
	for _, d := range all {
		if filter(d) {
			out = append(out, d)
		}
	}
	return out, nil
}

// EnumerateFIDO lists all attached USB HID devices advertising the FIDO
// Alliance Usage Page (0xF1D0) and Usage (0x01).
func EnumerateFIDO() ([]DeviceInfo, error) {
	return Enumerate(func(d DeviceInfo) bool { return d.IsFIDO() })
}

// Open opens the USB HID device at path.
func Open(path string) (Device, error) {
	return currentBackend().Open(path)
}
