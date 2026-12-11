//go:build windows

package hid

import (
	"context"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modSetupAPI = windows.NewLazySystemDLL("setupapi.dll")
	modHID      = windows.NewLazySystemDLL("hid.dll")

	procSetupDiGetClassDevsW             = modSetupAPI.NewProc("SetupDiGetClassDevsW")
	procSetupDiEnumDeviceInterfaces      = modSetupAPI.NewProc("SetupDiEnumDeviceInterfaces")
	procSetupDiGetDeviceInterfaceDetailW = modSetupAPI.NewProc("SetupDiGetDeviceInterfaceDetailW")
	procSetupDiDestroyDeviceInfoList     = modSetupAPI.NewProc("SetupDiDestroyDeviceInfoList")

	procHidDGetHidGuid             = modHID.NewProc("HidD_GetHidGuid")
	procHidDGetAttributes          = modHID.NewProc("HidD_GetAttributes")
	procHidDGetPreparsedData       = modHID.NewProc("HidD_GetPreparsedData")
	procHidDFreePreparsedData      = modHID.NewProc("HidD_FreePreparsedData")
	procHidPGetCaps                = modHID.NewProc("HidP_GetCaps")
	procHidDGetManufacturerString  = modHID.NewProc("HidD_GetManufacturerString")
	procHidDGetProductString       = modHID.NewProc("HidD_GetProductString")
	procHidDGetSerialNumberString  = modHID.NewProc("HidD_GetSerialNumberString")
	procHidDGetFeature             = modHID.NewProc("HidD_GetFeature")
	procHidDSetFeature             = modHID.NewProc("HidD_SetFeature")
)

const (
	digcfPresent         = 0x00000002
	digcfDeviceInterface = 0x00000010
)

type spDeviceInterfaceData struct {
	cbSize             uint32
	interfaceClassGuid windows.GUID
	flags              uint32
	reserved           uintptr
}

type hiddAttributes struct {
	size          uint32
	vendorID      uint16
	productID     uint16
	versionNumber uint16
}

type hidpCaps struct {
	usage                     uint16
	usagePage                 uint16
	inputReportByteLength     uint16
	outputReportByteLength    uint16
	featureReportByteLength   uint16
	reserved                  [17]uint16
	numberLinkCollectionNodes uint16
	numberInputButtonCaps     uint16
	numberInputValueCaps      uint16
	numberInputDataIndices    uint16
	numberOutputButtonCaps    uint16
	numberOutputValueCaps     uint16
	numberOutputDataIndices   uint16
	numberFeatureButtonCaps   uint16
	numberFeatureValueCaps    uint16
	numberFeatureDataIndices  uint16
}

type osBackend struct{}

func (osBackend) Enumerate() ([]DeviceInfo, error) {
	var guid windows.GUID
	_, _, _ = procHidDGetHidGuid.Call(uintptr(unsafe.Pointer(&guid)))

	devInfoSet, _, err := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&guid)),
		0,
		0,
		digcfPresent|digcfDeviceInterface,
	)
	if windows.Handle(devInfoSet) == windows.InvalidHandle {
		return nil, fmt.Errorf("hid: SetupDiGetClassDevsW: %w", err)
	}
	defer func() { _, _, _ = procSetupDiDestroyDeviceInfoList.Call(devInfoSet) }()

	var out []DeviceInfo
	for idx := uint32(0); ; idx++ {
		var ifaceData spDeviceInterfaceData
		ifaceData.cbSize = uint32(unsafe.Sizeof(ifaceData))
		r, _, _ := procSetupDiEnumDeviceInterfaces.Call(
			devInfoSet,
			0,
			uintptr(unsafe.Pointer(&guid)),
			uintptr(idx),
			uintptr(unsafe.Pointer(&ifaceData)),
		)
		if r == 0 {
			break
		}

		var reqSize uint32
		_, _, _ = procSetupDiGetDeviceInterfaceDetailW.Call(
			devInfoSet,
			uintptr(unsafe.Pointer(&ifaceData)),
			0,
			0,
			uintptr(unsafe.Pointer(&reqSize)),
			0,
		)
		if reqSize < 6 {
			continue
		}
		buf := make([]byte, reqSize)
		// cbSize for SP_DEVICE_INTERFACE_DETAIL_DATA_W is 8 on 64-bit, 6 on 32-bit.
		cbSize := uint32(6)
		if unsafe.Sizeof(uintptr(0)) == 8 {
			cbSize = 8
		}
		*(*uint32)(unsafe.Pointer(&buf[0])) = cbSize
		r, _, _ = procSetupDiGetDeviceInterfaceDetailW.Call(
			devInfoSet,
			uintptr(unsafe.Pointer(&ifaceData)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(reqSize),
			0,
			0,
		)
		if r == 0 {
			continue
		}
		pathUTF16 := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[4])), (reqSize-4)/2)
		devPath := windows.UTF16ToString(pathUTF16)
		if info, ok := inspectWindowsHID(devPath); ok {
			out = append(out, info)
		}
	}
	return out, nil
}

func inspectWindowsHID(path string) (DeviceInfo, bool) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return DeviceInfo{}, false
	}
	h, err := windows.CreateFile(p16, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return DeviceInfo{}, false
	}
	defer func() { _ = windows.CloseHandle(h) }()

	info := DeviceInfo{Path: path, InputReportLen: 64, OutputReportLen: 64}
	var attrs hiddAttributes
	attrs.size = uint32(unsafe.Sizeof(attrs))
	if r, _, _ := procHidDGetAttributes.Call(uintptr(h), uintptr(unsafe.Pointer(&attrs))); r != 0 {
		info.VendorID = attrs.vendorID
		info.ProductID = attrs.productID
	}

	var preparsed uintptr
	if r, _, _ := procHidDGetPreparsedData.Call(uintptr(h), uintptr(unsafe.Pointer(&preparsed))); r != 0 {
		var caps hidpCaps
		if r2, _, _ := procHidPGetCaps.Call(preparsed, uintptr(unsafe.Pointer(&caps))); r2 == 0x00110000 { // HIDP_STATUS_SUCCESS
			info.UsagePage = caps.usagePage
			info.Usage = caps.usage
			if caps.inputReportByteLength > 1 {
				info.InputReportLen = int(caps.inputReportByteLength) - 1
			}
			if caps.outputReportByteLength > 1 {
				info.OutputReportLen = int(caps.outputReportByteLength) - 1
			}
			if caps.featureReportByteLength > 1 {
				info.FeatureReportLen = int(caps.featureReportByteLength) - 1
			}
		}
		_, _, _ = procHidDFreePreparsedData.Call(preparsed)
	}

	info.Manufacturer = winHIDString(h, procHidDGetManufacturerString)
	info.Product = winHIDString(h, procHidDGetProductString)
	info.Serial = winHIDString(h, procHidDGetSerialNumberString)
	return info, true
}

func winHIDString(h windows.Handle, proc *windows.LazyProc) string {
	buf := make([]uint16, 128)
	if r, _, _ := proc.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2)); r != 0 {
		return windows.UTF16ToString(buf)
	}
	return ""
}

func (osBackend) Open(path string) (Device, error) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(
		p16,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrPermission, path, err)
	}
	info, _ := inspectWindowsHID(path)
	return &windowsDevice{h: h, info: info}, nil
}

type windowsDevice struct {
	mu     sync.Mutex
	h      windows.Handle
	closed bool
	info   DeviceInfo
}

func (d *windowsDevice) Info() DeviceInfo { return d.info }

func (d *windowsDevice) Read(ctx context.Context, buf []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.mu.Lock()
	h := d.h
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return 0, ErrClosed
	}

	// Windows HID reports always include a leading report ID byte (0x00 for unnumbered).
	raw := make([]byte, 1+d.info.InputReportLen)
	var n uint32
	if err := windows.ReadFile(h, raw, &n, nil); err != nil {
		return 0, fmt.Errorf("hid: ReadFile: %w", err)
	}
	if !d.info.HasReportIDs && n > 0 {
		return copy(buf, raw[1:n]), nil
	}
	return copy(buf, raw[:n]), nil
}

func (d *windowsDevice) Write(ctx context.Context, report []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	wire := report
	if !d.info.HasReportIDs {
		wire = make([]byte, 1+d.info.OutputReportLen)
		wire[0] = 0x00
		copy(wire[1:], report)
	}
	var n uint32
	if err := windows.WriteFile(d.h, wire, &n, nil); err != nil {
		return 0, fmt.Errorf("hid: WriteFile: %w", err)
	}
	if !d.info.HasReportIDs && n > 0 {
		return int(n) - 1, nil
	}
	return int(n), nil
}

func (d *windowsDevice) GetFeatureReport(buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, fmt.Errorf("hid: empty feature report buffer")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	r, _, err := procHidDGetFeature.Call(uintptr(d.h), uintptr(unsafe.Pointer(&buf[0])), uintptr(uint32(len(buf))))
	if r == 0 {
		return 0, fmt.Errorf("hid: HidD_GetFeature: %w", err)
	}
	if d.info.FeatureReportLen > 0 && d.info.FeatureReportLen+1 < len(buf) {
		return d.info.FeatureReportLen + 1, nil
	}
	return len(buf), nil
}

func (d *windowsDevice) SendFeatureReport(report []byte) (int, error) {
	if len(report) == 0 {
		return 0, fmt.Errorf("hid: empty feature report")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	r, _, err := procHidDSetFeature.Call(uintptr(d.h), uintptr(unsafe.Pointer(&report[0])), uintptr(uint32(len(report))))
	if r == 0 {
		return 0, fmt.Errorf("hid: HidD_SetFeature: %w", err)
	}
	return len(report), nil
}

func (d *windowsDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	return windows.CloseHandle(d.h)
}
