package hidtest_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/smartcard-go/hid"
	"github.com/smartcard-go/hid/hidtest"
)

func TestHidtestEnumerateAndIO(t *testing.T) {
	svc := hidtest.Use(t)
	svc.AddDevice(hid.DeviceInfo{
		Path:      "/dev/hidraw0",
		VendorID:  0x1050,
		ProductID: 0x0407,
		UsagePage: hid.UsagePageFIDO,
		Usage:     hid.UsageFIDO,
		Product:   "Yubico YubiKey FIDO+CCID",
	}, func(report []byte) ([][]byte, error) {
		return [][]byte{append([]byte("echo:"), report...)}, nil
	})
	svc.AddDevice(hid.DeviceInfo{
		Path:      "/dev/hidraw1",
		VendorID:  0x046D,
		ProductID: 0xC52B,
		UsagePage: 0x0001,
		Usage:     0x02,
		Product:   "USB Mouse",
	}, nil)

	fidoDevs, err := hid.EnumerateFIDO()
	if err != nil || len(fidoDevs) != 1 || fidoDevs[0].Path != "/dev/hidraw0" {
		t.Fatalf("EnumerateFIDO = (%+v, %v)", fidoDevs, err)
	}

	dev, err := hid.Open("/dev/hidraw0")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = dev.Close() }()

	ctx := context.Background()
	if _, err := dev.Write(ctx, []byte("ping")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	buf := make([]byte, 64)
	n, err := dev.Read(ctx, buf)
	if err != nil || !bytes.Equal(buf[:n], []byte("echo:ping")) {
		t.Fatalf("Read = (%q, %v), want echo:ping", buf[:n], err)
	}
}
