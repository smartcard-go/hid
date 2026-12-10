package hid_test

import (
	"testing"

	"github.com/smartcard-go/hid"
)

func TestParseFIDOReportDescriptor(t *testing.T) {
	// Standard FIDO Alliance CTAPHID 64-byte report descriptor (CTAPHID §4).
	fidoDesc := []byte{
		0x06, 0xD0, 0xF1, // Usage Page (FIDO Alliance 0xF1D0)
		0x09, 0x01, // Usage (U2F/FIDO Authenticator 0x01)
		0xA1, 0x01, // Collection (Application)
		0x09, 0x20, //   Usage (Data In)
		0x15, 0x00, //   Logical Minimum (0)
		0x26, 0xFF, 0x00, // Logical Maximum (255)
		0x75, 0x08, //   Report Size (8)
		0x95, 0x40, //   Report Count (64)
		0x81, 0x02, //   Input (Data, Var, Abs)
		0x09, 0x21, //   Usage (Data Out)
		0x15, 0x00,
		0x26, 0xFF, 0x00,
		0x75, 0x08,
		0x95, 0x40,
		0x91, 0x02, //   Output (Data, Var, Abs)
		0xC0, // End Collection
	}

	got := hid.ParseReportDescriptor(fidoDesc)
	if got.UsagePage != hid.UsagePageFIDO || got.Usage != hid.UsageFIDO {
		t.Fatalf("UsagePage/Usage = (0x%04X, 0x%02X), want (0xF1D0, 0x01)", got.UsagePage, got.Usage)
	}
	if got.InputReportLen != 64 || got.OutputReportLen != 64 || got.HasReportIDs {
		t.Fatalf("unexpected report lens/ids: %+v", got)
	}
}
