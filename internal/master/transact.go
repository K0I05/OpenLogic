// Package master implements the client side of Modbus: transactions, polling,
// writing, scanning and logging.
package master

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/K0I05/OpenLogic/internal/link"
	"github.com/K0I05/OpenLogic/internal/modbus"
)

// Outcome classifies how a transaction ended.
type Outcome string

const (
	OK        Outcome = "ok"
	Sent      Outcome = "sent" // broadcast, no reply expected
	Exception Outcome = "exception"
	Timeout   Outcome = "timeout"
	Damaged   Outcome = "damaged" // bytes arrived but no valid frame
	Mismatch  Outcome = "mismatch"
	IOError   Outcome = "io"
	Cancelled Outcome = "cancelled"
)

// Options control one transaction.
type Options struct {
	Mode     modbus.Mode
	Timeout  time.Duration
	Wide     bool // two-byte unit IDs
	Echo     bool // strip the echo of our own request
	Reg32    bool // 32-bit Enron registers
	Flexible bool // accept any reply length
}

// Reply is the result of one transaction.
type Reply struct {
	Outcome  Outcome
	Err      error
	Hints    []string
	Sent     []byte
	Received []byte // everything that arrived, unfiltered
	PDU      []byte
	Started  time.Time
	Elapsed  time.Duration
}

const (
	slice = 25 * time.Millisecond
	quiet = 60 * time.Millisecond // silence that ends a frame of unknown length
)

// Transact sends one request and waits for its answer. It logs nothing and
// does not retry.
func Transact(ctx context.Context, c link.Conn, tx, unit uint16, pdu []byte, o Options) Reply {
	r := Reply{Started: time.Now()}
	fail := func(out Outcome, err error, hints ...string) Reply {
		r.Outcome, r.Err, r.Hints = out, err, append(r.Hints, hints...)
		return r
	}
	raw, err := modbus.Encode(o.Mode, modbus.Frame{TxID: tx, Unit: unit, PDU: pdu}, o.Wide)
	if err != nil {
		return fail(Mismatch, err)
	}
	r.Sent = raw
	c.Drain()
	if err := c.Write(raw); err != nil {
		return fail(IOError, fmt.Errorf("sending failed: %w", err))
	}
	start := time.Now()
	if unit == 0 && o.Mode != modbus.TCP {
		r.Outcome = Sent
		sleep(ctx, 100*time.Millisecond) // turnaround delay from the specification
		return r
	}
	var (
		buf      []byte
		chunk    [512]byte
		last     = start
		deadline = start.Add(o.Timeout)
		echoed   bool
		foreign  = -1
		late     bool
	)
	for {
		if ctx.Err() != nil {
			return fail(Cancelled, errors.New("cancelled"))
		}
		now := time.Now()
		if !now.Before(deadline) {
			break
		}
		n, err := c.Read(chunk[:], min(slice, deadline.Sub(now)))
		if n > 0 {
			last = time.Now()
			r.Elapsed = last.Sub(start)
			buf = append(buf, chunk[:n]...)
			r.Received = append(r.Received, chunk[:n]...)
		}
		if err != nil && n == 0 {
			return fail(IOError, fmt.Errorf("the connection was lost while waiting for the reply: %w", err))
		}
		if o.Echo && !echoed {
			if bytes.HasPrefix(buf, raw) {
				buf, echoed = buf[len(raw):], true
			} else if bytes.HasPrefix(raw, buf) {
				continue // still receiving the echo, or nothing yet
			}
		}
		for len(buf) > 0 {
			f, used, err := modbus.DecodeResponse(o.Mode, buf, o.Wide)
			if err != nil {
				settled := time.Since(last) >= quiet
				if errors.Is(err, modbus.ErrIncomplete) && !settled {
					break
				}
				if o.Mode == modbus.RTU && settled {
					if !echoed && bytes.HasPrefix(buf, raw) && !sameAsRequest(pdu) {
						buf, echoed = buf[len(raw):], true
						r.Hints = append(r.Hints, "The adapter repeats what it sends. Turn on \"Remove echo\" so replies are read faster.")
						continue
					}
					if w, e := modbus.DecodeWhole(buf, o.Wide); e == nil {
						f, used, err = w, len(buf), nil
					} else if g, s, end, ok := modbus.FindRTU(buf, o.Wide, true); ok && g.Unit == unit {
						r.Hints = append(r.Hints, fmt.Sprintf("%d stray bytes arrived before the reply. Check termination, biasing and grounding on the bus.", s))
						f, used, err = g, end, nil
					}
				}
				if errors.Is(err, modbus.ErrIncomplete) {
					break
				}
				if err != nil {
					if o.Mode == modbus.RTU && !settled {
						break
					}
					return fail(Damaged, err, diagnose(o, raw, buf)...)
				}
			}
			buf = buf[used:]
			if o.Mode == modbus.TCP && f.TxID != tx {
				late = true
				continue
			}
			if f.Unit != unit {
				if o.Mode != modbus.TCP {
					foreign = int(f.Unit)
					continue
				}
				r.Hints = append(r.Hints, fmt.Sprintf("The reply carries unit ID %d instead of %d. Some servers ignore the unit ID.", f.Unit, unit))
			}
			r.PDU = f.PDU
			err = modbus.CheckResponse(pdu, f.PDU, o.Reg32, o.Flexible)
			var ex *modbus.Exception
			switch {
			case err == nil:
				r.Outcome = OK
				return r
			case errors.As(err, &ex):
				return fail(Exception, ex, ex.Advice())
			}
			return fail(Mismatch, err)
		}
	}
	switch {
	case foreign >= 0:
		return fail(Timeout, fmt.Errorf("no reply from unit %d", unit),
			fmt.Sprintf("Unit %d answered instead. Check the unit ID, and whether two masters share the bus.", foreign))
	case late:
		return fail(Timeout, errors.New("only replies to earlier requests arrived"),
			"The device answers more slowly than the timeout allows. Increase the timeout.")
	case len(r.Received) > 0:
		return fail(Damaged, fmt.Errorf("the reply is incomplete: %d bytes arrived in %s", len(r.Received), o.Timeout), diagnose(o, raw, buf)...)
	}
	return fail(Timeout, fmt.Errorf("no reply within %s", o.Timeout), silence(o, unit)...)
}

// sameAsRequest reports whether a correct reply looks exactly like the
// request, in which case an echo cannot be told apart from an answer.
func sameAsRequest(pdu []byte) bool {
	return pdu[0] == 5 || pdu[0] == 6 || pdu[0] == 8 || pdu[0] == 22
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func silence(o Options, unit uint16) []string {
	if o.Mode == modbus.TCP {
		return []string{
			fmt.Sprintf("The connection is open, so the network is fine. Check unit ID %d; many TCP devices expect 1 or 255.", unit),
			"If the device sits behind a serial converter, it may need RTU over TCP framing.",
		}
	}
	return []string{
		fmt.Sprintf("Check that unit ID %d is correct and the device is powered.", unit),
		"Check that baud rate, parity and stop bits match the device.",
		"On RS-485, try swapping the A and B wires. On RS-232, try a null modem cable.",
	}
}

// diagnose explains bytes that did not form a valid reply.
func diagnose(o Options, sent, got []byte) []string {
	if len(got) == 0 {
		return nil
	}
	if o.Mode != modbus.ASCII {
		if _, _, err := modbus.DecodeResponse(modbus.ASCII, got, o.Wide); err == nil {
			return []string{"The device is answering in Modbus ASCII. Change the framing to ASCII."}
		}
	}
	if o.Mode != modbus.RTU {
		if _, _, err := modbus.DecodeResponse(modbus.RTU, got, o.Wide); err == nil {
			return []string{"The device is answering in Modbus RTU. Change the framing to RTU."}
		}
	}
	if o.Mode != modbus.TCP {
		if _, _, err := modbus.DecodeResponse(modbus.TCP, got, false); err == nil {
			return []string{"The device is answering in Modbus TCP. Change the framing to Modbus TCP."}
		}
	}
	same := true
	for _, b := range got {
		same = same && b == got[0]
	}
	if same && (got[0] == 0 || got[0] == 0xFF) {
		return []string{"Only idle-level bytes arrived. Check the A/B polarity and the bus biasing."}
	}
	if o.Mode == modbus.RTU {
		if n := len(sent); len(got) >= 2 && got[0] == sent[0] && n > 1 && got[1]&0x7F == sent[1] {
			return []string{"The start of the reply is right but the rest is damaged. This points to electrical noise, missing termination or a cable that is too long.", "A longer timeout helps if the reply was cut off."}
		}
		return []string{"The bytes make no sense at these settings. The baud rate or parity is probably wrong; \"Find serial settings\" can test the usual combinations."}
	}
	return nil
}
