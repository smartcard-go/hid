//go:build darwin

package hid

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Pure-Go macOS IOKit + CoreFoundation HID backend using ebitengine/purego (CGO_ENABLED=0).
var (
	darwinInitOnce sync.Once
	darwinInitErr  error

	cfStringCreateWithCString func(alloc uintptr, cStr string, encoding uint32) uintptr
	cfStringGetCString        func(str uintptr, buf *byte, bufSize int64, encoding uint32) bool
	cfNumberGetValue          func(num uintptr, theType int64, valPtr unsafe.Pointer) bool
	cfSetGetCount             func(set uintptr) int64
	cfSetGetValues            func(set uintptr, values *uintptr)
	cfRelease                 func(cf uintptr)
	cfRunLoopGetCurrent       func() uintptr
	cfRunLoopRunInMode        func(mode uintptr, seconds float64, returnAfterSourceHandled bool) int32
	cfRunLoopStop             func(rl uintptr)

	ioHIDManagerCreate                    func(allocator uintptr, options uint32) uintptr
	ioHIDManagerSetDeviceMatching         func(manager, matching uintptr)
	ioHIDManagerOpen                      func(manager uintptr, options uint32) int32
	ioHIDManagerClose                     func(manager uintptr, options uint32) int32
	ioHIDManagerCopyDevices               func(manager uintptr) uintptr
	ioHIDDeviceGetProperty                func(device, key uintptr) uintptr
	ioHIDDeviceOpen                       func(device uintptr, options uint32) int32
	ioHIDDeviceClose                      func(device uintptr, options uint32) int32
	ioHIDDeviceSetReport                  func(device uintptr, reportType int32, reportID int64, report *byte, reportLength int64) int32
	ioHIDDeviceScheduleWithRunLoop        func(device, runLoop, mode uintptr)
	ioHIDDeviceUnscheduleFromRunLoop      func(device, runLoop, mode uintptr)
	ioHIDDeviceRegisterInputReportCallback func(device uintptr, report *byte, reportLength int64, callback, context uintptr)

	kCFRunLoopDefaultMode uintptr
)

const (
	kCFStringEncodingUTF8 = 0x08000100
	kCFNumberSInt32Type   = 3
	kIOHIDReportTypeOutput = 1
)

func initDarwinHID() error {
	darwinInitOnce.Do(func() {
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			darwinInitErr = fmt.Errorf("hid: load CoreFoundation: %w", err)
			return
		}
		iokit, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			darwinInitErr = fmt.Errorf("hid: load IOKit: %w", err)
			return
		}

		purego.RegisterLibFunc(&cfStringCreateWithCString, cf, "CFStringCreateWithCString")
		purego.RegisterLibFunc(&cfStringGetCString, cf, "CFStringGetCString")
		purego.RegisterLibFunc(&cfNumberGetValue, cf, "CFNumberGetValue")
		purego.RegisterLibFunc(&cfSetGetCount, cf, "CFSetGetCount")
		purego.RegisterLibFunc(&cfSetGetValues, cf, "CFSetGetValues")
		purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
		purego.RegisterLibFunc(&cfRunLoopGetCurrent, cf, "CFRunLoopGetCurrent")
		purego.RegisterLibFunc(&cfRunLoopRunInMode, cf, "CFRunLoopRunInMode")
		purego.RegisterLibFunc(&cfRunLoopStop, cf, "CFRunLoopStop")

		kCFRunLoopDefaultMode = cfStringCreateWithCString(0, "kCFRunLoopDefaultMode", kCFStringEncodingUTF8)

		purego.RegisterLibFunc(&ioHIDManagerCreate, iokit, "IOHIDManagerCreate")
		purego.RegisterLibFunc(&ioHIDManagerSetDeviceMatching, iokit, "IOHIDManagerSetDeviceMatching")
		purego.RegisterLibFunc(&ioHIDManagerOpen, iokit, "IOHIDManagerOpen")
		purego.RegisterLibFunc(&ioHIDManagerClose, iokit, "IOHIDManagerClose")
		purego.RegisterLibFunc(&ioHIDManagerCopyDevices, iokit, "IOHIDManagerCopyDevices")
		purego.RegisterLibFunc(&ioHIDDeviceGetProperty, iokit, "IOHIDDeviceGetProperty")
		purego.RegisterLibFunc(&ioHIDDeviceOpen, iokit, "IOHIDDeviceOpen")
		purego.RegisterLibFunc(&ioHIDDeviceClose, iokit, "IOHIDDeviceClose")
		purego.RegisterLibFunc(&ioHIDDeviceSetReport, iokit, "IOHIDDeviceSetReport")
		purego.RegisterLibFunc(&ioHIDDeviceScheduleWithRunLoop, iokit, "IOHIDDeviceScheduleWithRunLoop")
		purego.RegisterLibFunc(&ioHIDDeviceUnscheduleFromRunLoop, iokit, "IOHIDDeviceUnscheduleFromRunLoop")
		purego.RegisterLibFunc(&ioHIDDeviceRegisterInputReportCallback, iokit, "IOHIDDeviceRegisterInputReportCallback")
	})
	return darwinInitErr
}

type osBackend struct{}

func (osBackend) Enumerate() ([]DeviceInfo, error) {
	if err := initDarwinHID(); err != nil {
		return nil, err
	}
	mgr := ioHIDManagerCreate(0, 0)
	if mgr == 0 {
		return nil, fmt.Errorf("hid: IOHIDManagerCreate failed")
	}
	defer func() {
		ioHIDManagerClose(mgr, 0)
		cfRelease(mgr)
	}()
	ioHIDManagerSetDeviceMatching(mgr, 0)
	if rc := ioHIDManagerOpen(mgr, 0); rc != 0 {
		return nil, fmt.Errorf("hid: IOHIDManagerOpen failed: 0x%x", uint32(rc))
	}
	set := ioHIDManagerCopyDevices(mgr)
	if set == 0 {
		return nil, nil
	}
	defer cfRelease(set)
	count := cfSetGetCount(set)
	if count <= 0 {
		return nil, nil
	}
	devs := make([]uintptr, count)
	cfSetGetValues(set, &devs[0])

	out := make([]DeviceInfo, 0, count)
	for i, dev := range devs {
		info := darwinDeviceInfo(dev, i)
		out = append(out, info)
	}
	return out, nil
}

func (osBackend) Open(path string) (Device, error) {
	if err := initDarwinHID(); err != nil {
		return nil, err
	}
	mgr := ioHIDManagerCreate(0, 0)
	if mgr == 0 {
		return nil, fmt.Errorf("hid: IOHIDManagerCreate failed")
	}
	ioHIDManagerSetDeviceMatching(mgr, 0)
	if rc := ioHIDManagerOpen(mgr, 0); rc != 0 {
		cfRelease(mgr)
		return nil, fmt.Errorf("hid: IOHIDManagerOpen failed: 0x%x", uint32(rc))
	}
	set := ioHIDManagerCopyDevices(mgr)
	if set == 0 {
		ioHIDManagerClose(mgr, 0)
		cfRelease(mgr)
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	count := cfSetGetCount(set)
	devs := make([]uintptr, count)
	if count > 0 {
		cfSetGetValues(set, &devs[0])
	}
	var target uintptr
	var targetInfo DeviceInfo
	for i, dev := range devs {
		info := darwinDeviceInfo(dev, i)
		if info.Path == path {
			target = dev
			targetInfo = info
			break
		}
	}
	cfRelease(set)
	if target == 0 {
		ioHIDManagerClose(mgr, 0)
		cfRelease(mgr)
		return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	if rc := ioHIDDeviceOpen(target, 0); rc != 0 {
		ioHIDManagerClose(mgr, 0)
		cfRelease(mgr)
		return nil, fmt.Errorf("%w: IOHIDDeviceOpen 0x%x", ErrPermission, uint32(rc))
	}

	d := &darwinDevice{
		mgr:    mgr,
		dev:    target,
		info:   targetInfo,
		inCh:   make(chan []byte, 32),
		doneCh: make(chan struct{}),
		inBuf:  make([]byte, max(targetInfo.InputReportLen, 64)),
	}
	d.startReadLoop()
	return d, nil
}

func darwinDeviceInfo(dev uintptr, idx int) DeviceInfo {
	vid := uint16(darwinIntProp(dev, "VendorID"))
	pid := uint16(darwinIntProp(dev, "ProductID"))
	locID := darwinIntProp(dev, "LocationID")
	usagePage := uint16(darwinIntProp(dev, "PrimaryUsagePage"))
	usage := uint16(darwinIntProp(dev, "PrimaryUsage"))
	inLen := int(darwinIntProp(dev, "MaxInputReportSize"))
	outLen := int(darwinIntProp(dev, "MaxOutputReportSize"))
	if inLen <= 0 {
		inLen = 64
	}
	if outLen <= 0 {
		outLen = 64
	}
	path := fmt.Sprintf("iokit://%04x:%04x/%x/%x:%x/%d", vid, pid, uint32(locID), usagePage, usage, idx)
	return DeviceInfo{
		Path:            path,
		VendorID:        vid,
		ProductID:       pid,
		UsagePage:       usagePage,
		Usage:           usage,
		Manufacturer:    darwinStrProp(dev, "Manufacturer"),
		Product:         darwinStrProp(dev, "Product"),
		Serial:          darwinStrProp(dev, "SerialNumber"),
		InputReportLen:  inLen,
		OutputReportLen: outLen,
	}
}

func darwinIntProp(dev uintptr, key string) int32 {
	k := cfStringCreateWithCString(0, key, kCFStringEncodingUTF8)
	if k == 0 {
		return 0
	}
	defer cfRelease(k)
	prop := ioHIDDeviceGetProperty(dev, k)
	if prop == 0 {
		return 0
	}
	var val int32
	if !cfNumberGetValue(prop, kCFNumberSInt32Type, unsafe.Pointer(&val)) {
		return 0
	}
	return val
}

func darwinStrProp(dev uintptr, key string) string {
	k := cfStringCreateWithCString(0, key, kCFStringEncodingUTF8)
	if k == 0 {
		return ""
	}
	defer cfRelease(k)
	prop := ioHIDDeviceGetProperty(dev, k)
	if prop == 0 {
		return ""
	}
	buf := make([]byte, 256)
	if !cfStringGetCString(prop, &buf[0], int64(len(buf)), kCFStringEncodingUTF8) {
		return ""
	}
	for i, b := range buf {
		if b == 0 {
			return string(buf[:i])
		}
	}
	return string(buf)
}

type darwinDevice struct {
	mu      sync.Mutex
	mgr     uintptr
	dev     uintptr
	rl      uintptr
	closed  bool
	info    DeviceInfo
	inBuf   []byte
	inCh    chan []byte
	doneCh  chan struct{}
}

func (d *darwinDevice) startReadLoop() {
	ready := make(chan struct{})
	cb := purego.NewCallback(func(_ uintptr, _ int32, _ uintptr, _ int32, _ uint32, report *byte, reportLen int64) uintptr {
		if reportLen > 0 && report != nil {
			pkt := make([]byte, reportLen)
			copy(pkt, unsafe.Slice(report, reportLen))
			select {
			case d.inCh <- pkt:
			default:
			}
		}
		return 0
	})
	go func() {
		rl := cfRunLoopGetCurrent()
		d.mu.Lock()
		d.rl = rl
		d.mu.Unlock()
		ioHIDDeviceScheduleWithRunLoop(d.dev, rl, kCFRunLoopDefaultMode)
		ioHIDDeviceRegisterInputReportCallback(d.dev, &d.inBuf[0], int64(len(d.inBuf)), cb, 0)
		close(ready)
		for {
			select {
			case <-d.doneCh:
				ioHIDDeviceUnscheduleFromRunLoop(d.dev, rl, kCFRunLoopDefaultMode)
				return
			default:
				cfRunLoopRunInMode(kCFRunLoopDefaultMode, 0.05, true)
			}
		}
	}()
	<-ready
}

func (d *darwinDevice) Info() DeviceInfo { return d.info }

func (d *darwinDevice) Read(ctx context.Context, buf []byte) (int, error) {
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-d.doneCh:
		return 0, ErrClosed
	case pkt := <-d.inCh:
		return copy(buf, pkt), nil
	}
}

func (d *darwinDevice) Write(ctx context.Context, report []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	if len(report) == 0 {
		return 0, nil
	}
	var reportID int64
	payload := report
	if d.info.HasReportIDs {
		reportID = int64(report[0])
		payload = report[1:]
	}
	rc := ioHIDDeviceSetReport(d.dev, kIOHIDReportTypeOutput, reportID, &payload[0], int64(len(payload)))
	if rc != 0 {
		return 0, fmt.Errorf("hid: IOHIDDeviceSetReport failed: 0x%x", uint32(rc))
	}
	return len(report), nil
}

func (d *darwinDevice) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	close(d.doneCh)
	rl := d.rl
	d.mu.Unlock()
	if rl != 0 {
		cfRunLoopStop(rl)
	}
	ioHIDDeviceClose(d.dev, 0)
	ioHIDManagerClose(d.mgr, 0)
	cfRelease(d.mgr)
	return nil
}

// Keep strconv referenced if needed.
var _ = strconv.Itoa
