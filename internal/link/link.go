// Package link opens the serial ports and TCP connections that carry Modbus.
package link

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.bug.st/serial"
	"go.bug.st/serial/enumerator"
)

// Conn is a byte channel to one bus or device.
type Conn interface {
	Write(b []byte) error
	// Read waits up to timeout. It returns 0, nil when nothing arrived.
	Read(b []byte, timeout time.Duration) (int, error)
	// Drain discards bytes that have already arrived.
	Drain()
	Close() error
}

// Serial holds serial port settings.
type Serial struct {
	Port      string `json:"port"`
	Baud      int    `json:"baud"`
	DataBits  int    `json:"dataBits"`
	Parity    string `json:"parity"`   // none, even, odd, mark, space
	StopBits  string `json:"stopBits"` // 1, 1.5, 2
	RTS       bool   `json:"rts"`      // raise RTS only while sending
	RTSBefore int    `json:"rtsBefore"`
	RTSAfter  int    `json:"rtsAfter"`
}

// String is the usual short form, such as "COM3 9600 8E1".
func (s Serial) String() string {
	p := "N"
	if s.Parity != "" {
		p = strings.ToUpper(s.Parity[:1])
	}
	return fmt.Sprintf("%s %d %d%s%s", s.Port, s.Baud, s.DataBits, p, s.StopBits)
}

// CharTime is how long one character takes on the wire.
func (s Serial) CharTime() time.Duration {
	if s.Baud <= 0 {
		return time.Millisecond
	}
	return time.Duration(float64(time.Second) * 11 / float64(s.Baud))
}

func (s Serial) mode() (*serial.Mode, error) {
	m := &serial.Mode{BaudRate: s.Baud, DataBits: s.DataBits}
	if s.Baud < 50 {
		return nil, errors.New("choose a baud rate")
	}
	if s.DataBits != 7 && s.DataBits != 8 {
		return nil, errors.New("data bits must be 7 or 8")
	}
	switch s.Parity {
	case "none", "":
		m.Parity = serial.NoParity
	case "even":
		m.Parity = serial.EvenParity
	case "odd":
		m.Parity = serial.OddParity
	case "mark":
		m.Parity = serial.MarkParity
	case "space":
		m.Parity = serial.SpaceParity
	default:
		return nil, fmt.Errorf("unknown parity %q", s.Parity)
	}
	switch s.StopBits {
	case "1", "":
		m.StopBits = serial.OneStopBit
	case "1.5":
		m.StopBits = serial.OnePointFiveStopBits
	case "2":
		m.StopBits = serial.TwoStopBits
	default:
		return nil, fmt.Errorf("unknown stop bits %q", s.StopBits)
	}
	return m, nil
}

type serialConn struct {
	p   serial.Port
	cfg Serial
}

// OpenSerial opens a port with exclusive access.
func OpenSerial(s Serial) (Conn, error) {
	if s.Port == "" {
		return nil, errors.New("choose a serial port")
	}
	m, err := s.mode()
	if err != nil {
		return nil, err
	}
	if s.RTS {
		m.InitialStatusBits = &serial.ModemOutputBits{DTR: true, RTS: false}
	}
	p, err := serial.Open(s.Port, m)
	if err != nil {
		return nil, serialError(s.Port, err)
	}
	_ = p.ResetInputBuffer()
	return &serialConn{p, s}, nil
}

func serialError(port string, err error) error {
	var pe *serial.PortError
	if errors.As(err, &pe) {
		switch pe.Code() {
		case serial.PortNotFound:
			return fmt.Errorf("%s was not found. Check that the adapter is plugged in, then refresh the port list", port)
		case serial.PortBusy:
			return fmt.Errorf("%s is in use by another program", port)
		case serial.PermissionDenied:
			return fmt.Errorf("no permission to open %s. On Linux, add your user to the dialout group and sign in again; on Windows, close the program that uses the port", port)
		case serial.InvalidSpeed, serial.InvalidDataBits, serial.InvalidParity, serial.InvalidStopBits:
			return fmt.Errorf("%s does not support these serial settings", port)
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s was not found", port)
	}
	return fmt.Errorf("%s: %w", port, err)
}

func (c *serialConn) Write(b []byte) error {
	if c.cfg.RTS {
		if err := c.p.SetRTS(true); err != nil {
			return fmt.Errorf("this port cannot switch RTS: %w", err)
		}
		time.Sleep(time.Duration(c.cfg.RTSBefore) * time.Millisecond)
	}
	for len(b) > 0 {
		n, err := c.p.Write(b)
		if err != nil {
			return serialError(c.cfg.Port, err)
		}
		b = b[n:]
	}
	if c.cfg.RTS {
		_ = c.p.Drain()
		time.Sleep(time.Duration(c.cfg.RTSAfter) * time.Millisecond)
		if err := c.p.SetRTS(false); err != nil {
			return fmt.Errorf("this port cannot switch RTS: %w", err)
		}
	}
	return nil
}

func (c *serialConn) Read(b []byte, d time.Duration) (int, error) {
	if d < time.Millisecond {
		d = time.Millisecond
	}
	if err := c.p.SetReadTimeout(d); err != nil {
		return 0, serialError(c.cfg.Port, err)
	}
	n, err := c.p.Read(b)
	if err != nil {
		return n, serialError(c.cfg.Port, err)
	}
	return n, nil
}

func (c *serialConn) Drain()       { _ = c.p.ResetInputBuffer() }
func (c *serialConn) Close() error { return c.p.Close() }

type netConn struct{ c net.Conn }

// Dial connects to a Modbus TCP device or a serial-over-IP converter.
func Dial(host string, port int, timeout time.Duration) (Conn, error) {
	host = strings.TrimSpace(host)
	if host == "" {
		return nil, errors.New("enter the device's IP address or host name")
	}
	if port < 1 || port > 65535 {
		return nil, errors.New("the port must be between 1 and 65535")
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	c, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, dialError(addr, err)
	}
	return &netConn{c}, nil
}

func dialError(addr string, err error) error {
	var dns *net.DNSError
	msg := err.Error()
	switch {
	case errors.As(err, &dns):
		return fmt.Errorf("the name %s could not be resolved", dns.Name)
	case strings.Contains(msg, "refused"):
		return fmt.Errorf("%s refused the connection. The host is up, but nothing accepts Modbus on that port", addr)
	case os.IsTimeout(err):
		return fmt.Errorf("%s did not answer. Check the address, the network cable and any firewall", addr)
	case strings.Contains(msg, "unreachable") || strings.Contains(msg, "no route"):
		return fmt.Errorf("there is no network route to %s. Check that this computer is on the same network", addr)
	}
	return err
}

// WrapNet adapts an accepted TCP connection.
func WrapNet(c net.Conn) Conn { return &netConn{c} }

func (c *netConn) Write(b []byte) error {
	_ = c.c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := c.c.Write(b)
	return err
}

func (c *netConn) Read(b []byte, d time.Duration) (int, error) {
	_ = c.c.SetReadDeadline(time.Now().Add(d))
	n, err := c.c.Read(b)
	if err != nil && os.IsTimeout(err) {
		err = nil
	}
	return n, err
}

func (c *netConn) Drain() {
	var b [512]byte
	for i := 0; i < 64; i++ {
		_ = c.c.SetReadDeadline(time.Now().Add(50 * time.Microsecond))
		if n, err := c.c.Read(b[:]); n == 0 || err != nil {
			return
		}
	}
}

func (c *netConn) Close() error { return c.c.Close() }

// Port describes a serial port on this computer.
type Port struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// Ports lists the serial ports, with USB details where the system has them.
func Ports() []Port {
	out := []Port{}
	list, err := enumerator.GetDetailedPortsList()
	if err != nil || len(list) == 0 {
		names, _ := serial.GetPortsList()
		for _, n := range names {
			out = append(out, Port{n, n})
		}
	}
	for _, p := range list {
		l := p.Name
		if p.Product != "" {
			l += " (" + p.Product + ")"
		} else if p.IsUSB {
			l += " (USB " + p.VID + ":" + p.PID + ")"
		}
		out = append(out, Port{p.Name, l})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Name, out[j].Name
		if len(a) != len(b) && strings.HasPrefix(a, "COM") {
			return len(a) < len(b)
		}
		return a < b
	})
	return out
}
