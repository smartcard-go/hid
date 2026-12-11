//go:build linux

package hid

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	// Linux hidraw ioctls (<linux/hidraw.h>).
	hidiocGRDescSize = 0x80044801 // _IOR('H', 0x01, int)
	hidiocGRDesc     = 0x90044802 // _IOR('H', 0x02, struct hidraw_report_descriptor)
	hidMaxDescSize   = 4096
)

func hidiocSFeature(n int) uintptr {
	return 0xC0004806 | (uintptr(n) << 16) // _IOWR('H', 0x06, byte[n])
}

func hidiocGFeature(n int) uintptr {
	return 0xC0004807 | (uintptr(n) << 16) // _IOWR('H', 0x07, byte[n])
}

type hidrawReportDescriptor struct {
	Size  uint32
	Value [hidMaxDescSize]byte
}

type osBackend struct{}

func (osBackend) Enumerate() ([]DeviceInfo, error) {
	entries, err := os.ReadDir("/sys/class/hidraw")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []DeviceInfo
	for _, de := range entries {
		name := de.Name()
		if !strings.HasPrefix(name, "hidraw") {
			continue
		}
		info, ok := inspectLinuxHidraw(name)
		if ok {
			out = append(out, info)
		}
	}
	return out, nil
}

func inspectLinuxHidraw(name string) (DeviceInfo, bool) {
	devPath := filepath.Join("/dev", name)
	sysDir := filepath.Join("/sys/class/hidraw", name, "device")

	info := DeviceInfo{
		Path:            devPath,
		InputReportLen:  64,
		OutputReportLen: 64,
	}

	// Parse uevent for HID_ID (bus:vid:pid), HID_NAME, HID_UNIQ.
	if f, err := os.Open(filepath.Join(sysDir, "uevent")); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), "=")
			if !ok {
				continue
			}
			switch k {
			case "HID_ID":
				parts := strings.Split(v, ":")
				if len(parts) == 3 {
					if vid, err := strconv.ParseUint(parts[1], 16, 16); err == nil {
						info.VendorID = uint16(vid)
					}
					if pid, err := strconv.ParseUint(parts[2], 16, 16); err == nil {
						info.ProductID = uint16(pid)
					}
				}
			case "HID_NAME":
				info.Product = strings.TrimSpace(v)
			case "HID_UNIQ":
				info.Serial = strings.TrimSpace(v)
			}
		}
		_ = f.Close()
	}

	// Parse report descriptor from sysfs (readable without root!) or fallback to ioctl.
	if rawDesc, err := os.ReadFile(filepath.Join(sysDir, "report_descriptor")); err == nil && len(rawDesc) > 0 {
		applyDescriptor(&info, rawDesc)
	} else if fd, err := unix.Open(devPath, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0); err == nil {
		if rawDesc, err := readDescriptorIoctl(fd); err == nil {
			applyDescriptor(&info, rawDesc)
		}
		_ = unix.Close(fd)
	}

	return info, true
}

func applyDescriptor(info *DeviceInfo, rawDesc []byte) {
	parsed := ParseReportDescriptor(rawDesc)
	info.UsagePage = parsed.UsagePage
	info.Usage = parsed.Usage
	if parsed.InputReportLen > 0 {
		info.InputReportLen = parsed.InputReportLen
	}
	if parsed.OutputReportLen > 0 {
		info.OutputReportLen = parsed.OutputReportLen
	}
	if parsed.FeatureReportLen > 0 {
		info.FeatureReportLen = parsed.FeatureReportLen
	}
	info.HasReportIDs = parsed.HasReportIDs
}

func readDescriptorIoctl(fd int) ([]byte, error) {
	var descSize int32
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), hidiocGRDescSize, uintptr(unsafe.Pointer(&descSize)))
	if errno != 0 {
		return nil, errno
	}
	if descSize <= 0 || descSize > hidMaxDescSize {
		return nil, fmt.Errorf("hid: invalid report descriptor size %d", descSize)
	}
	var desc hidrawReportDescriptor
	desc.Size = uint32(descSize)
	_, _, errno = unix.Syscall(unix.SYS_IOCTL, uintptr(fd), hidiocGRDesc, uintptr(unsafe.Pointer(&desc)))
	if errno != 0 {
		return nil, errno
	}
	out := make([]byte, desc.Size)
	copy(out, desc.Value[:desc.Size])
	return out, nil
}

func (osBackend) Open(path string) (Device, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, path)
		}
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			return nil, fmt.Errorf("%w: %s (check udev rules for hidraw access)", ErrPermission, path)
		}
		return nil, fmt.Errorf("hid: open %s: %w", path, err)
	}
	name := filepath.Base(path)
	info, _ := inspectLinuxHidraw(name)
	info.Path = path
	if rawDesc, err := readDescriptorIoctl(fd); err == nil {
		applyDescriptor(&info, rawDesc)
	}
	return &linuxDevice{fd: fd, info: info}, nil
}

type linuxDevice struct {
	mu     sync.Mutex
	fd     int
	closed bool
	info   DeviceInfo
}

func (d *linuxDevice) Info() DeviceInfo { return d.info }

func (d *linuxDevice) Read(ctx context.Context, buf []byte) (int, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		d.mu.Lock()
		if d.closed {
			d.mu.Unlock()
			return 0, ErrClosed
		}
		fd := d.fd
		d.mu.Unlock()

		// Poll in 50ms slices so context cancellation is responsive without waking constantly.
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("hid: poll: %w", err)
		}
		if n == 0 {
			continue
		}
		if fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return 0, ErrClosed
		}
		nr, err := unix.Read(fd, buf)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("hid: read: %w", err)
		}
		return nr, nil
	}
}

func (d *linuxDevice) Write(ctx context.Context, report []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}

	// Linux hidraw expects a leading 0x00 report ID byte when the device does not use numbered reports.
	wire := report
	if !d.info.HasReportIDs {
		wire = make([]byte, 1+len(report))
		wire[0] = 0x00
		copy(wire[1:], report)
	}
	n, err := unix.Write(d.fd, wire)
	if err != nil {
		return 0, fmt.Errorf("hid: write: %w", err)
	}
	if !d.info.HasReportIDs && n > 0 {
		n--
	}
	return n, nil
}

func (d *linuxDevice) GetFeatureReport(buf []byte) (int, error) {
	if len(buf) == 0 {
		return 0, errors.New("hid: empty feature report buffer")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	r1, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(d.fd), hidiocGFeature(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	if errno != 0 {
		return 0, fmt.Errorf("hid: HIDIOCGFEATURE: %w", errno)
	}
	return int(r1), nil
}

func (d *linuxDevice) SendFeatureReport(report []byte) (int, error) {
	if len(report) == 0 {
		return 0, errors.New("hid: empty feature report")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, ErrClosed
	}
	r1, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(d.fd), hidiocSFeature(len(report)), uintptr(unsafe.Pointer(&report[0])))
	if errno != 0 {
		return 0, fmt.Errorf("hid: HIDIOCSFEATURE: %w", errno)
	}
	return int(r1), nil
}

func (d *linuxDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	return unix.Close(d.fd)
}
