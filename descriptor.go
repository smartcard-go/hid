package hid

import "encoding/binary"

// ReportDescriptorInfo summarizes the top-level HID collection and report sizes
// parsed from a raw USB HID report descriptor (USB HID 1.11 §6.2.2).
type ReportDescriptorInfo struct {
	UsagePage        uint16
	Usage            uint16
	InputReportLen   int
	OutputReportLen  int
	FeatureReportLen int
	HasReportIDs     bool
}

// ParseReportDescriptor parses a raw USB HID report descriptor and extracts the
// primary UsagePage, Usage, InputReportLen, OutputReportLen, FeatureReportLen,
// and Report ID usage.
func ParseReportDescriptor(desc []byte) ReportDescriptorInfo {
	var info ReportDescriptorInfo
	var (
		usagePage   uint16
		usage       uint16
		reportSize  uint32
		reportCount uint32
		inBits      uint32
		outBits     uint32
		featBits    uint32
		gotTopUsage bool
	)

	for i := 0; i < len(desc); {
		prefix := desc[i]
		i++
		if prefix == 0xFE { // Long item
			if i+1 >= len(desc) {
				break
			}
			dataLen := int(desc[i])
			i += 2 + dataLen
			continue
		}

		sizeCode := prefix & 0x03
		var size int
		if sizeCode == 3 {
			size = 4
		} else {
			size = int(sizeCode)
		}
		if i+size > len(desc) {
			break
		}
		var val uint32
		switch size {
		case 1:
			val = uint32(desc[i])
		case 2:
			val = uint32(binary.LittleEndian.Uint16(desc[i : i+2]))
		case 4:
			val = binary.LittleEndian.Uint32(desc[i : i+4])
		}
		i += size

		typ := (prefix >> 2) & 0x03
		tag := (prefix >> 4) & 0x0F

		switch typ {
		case 0: // Main items
			switch tag {
			case 0x08: // Input
				inBits += reportSize * reportCount
			case 0x09: // Output
				outBits += reportSize * reportCount
			case 0x0A: // Collection
				if !gotTopUsage {
					info.UsagePage = usagePage
					info.Usage = usage
					gotTopUsage = true
				}
			case 0x0B: // Feature
				featBits += reportSize * reportCount
			}
		case 1: // Global items
			switch tag {
			case 0x00: // Usage Page
				usagePage = uint16(val)
				if !gotTopUsage && info.UsagePage == 0 {
					info.UsagePage = usagePage
				}
			case 0x07: // Report Size
				reportSize = val
			case 0x08: // Report ID
				info.HasReportIDs = true
			case 0x09: // Report Count
				reportCount = val
			}
		case 2: // Local items
			if tag == 0x00 { // Usage
				usage = uint16(val)
				if !gotTopUsage && info.Usage == 0 {
					info.Usage = usage
				}
			}
		}
	}

	if inBits > 0 {
		info.InputReportLen = int((inBits + 7) / 8)
	}
	if outBits > 0 {
		info.OutputReportLen = int((outBits + 7) / 8)
	}
	if featBits > 0 {
		info.FeatureReportLen = int((featBits + 7) / 8)
	}
	return info
}
