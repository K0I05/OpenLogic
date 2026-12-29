# OpenLogic

Open source tools for troubleshooting PLC and RTU devices over serial and IP.
There are three programs, for Windows and Linux. Each is a single file that needs no installation.

| Program | What it does |
|---|---|
| `olm-tcp-client` | Reads and writes devices over the network: Modbus TCP, RTU over TCP and ASCII over TCP |
| `olm-serial-master` | Reads and writes devices on a serial port, RS-232 or RS-485: Modbus RTU and ASCII |
| `olm-serial-slave` | Simulates a device for testing masters, SCADA and HMI software, on a serial port or the network |

## Start

Run the program. Its window opens in Microsoft Edge, Chrome or Chromium when one is installed, and otherwise in a tab of the default browser. The interface runs on your computer and works without internet access. The program ends about 20 seconds after you close its last window.

- **Windows:** the files are not code-signed, so SmartScreen may warn on first start. Choose "More info", then "Run anyway".
- **Linux:** to use serial ports, add yourself to the port's group and sign in again: `sudo usermod -aG dialout $USER`. Some distributions call the group `uucp`.

To try the tools without hardware, start the slave with "Network, Modbus TCP" on port 1502, then connect the TCP client to `127.0.0.1`, port 1502.

## TCP client and serial master

- **Polls:** any number of reads, each with its own unit, table, range, data types and repeat time.
- **Register lists:** the registers you choose, from any table and in any order, each with a label, type, byte order, scaling and unit. Neighbouring registers share a request, and a register that the device refuses does not hide the others. "Make register list" turns a poll into a list.
- **Data types:** signed, unsigned, hexadecimal, binary and BCD at 16 and 32 bits, 64-bit integers, 32-bit and 64-bit floats, and text, in all four byte orders. Types can differ per register. Changing a type re-reads the last reply without asking the device again.
- **Labels:** names, units and scaling per value, in polls and in register lists.
- **Addresses:** 0-based, 1-based or 40001 style.
- **Writing:** functions 05, 06, 15, 16 and 22. Writing is locked each time the program starts, until you turn on "Allow writes".
- **Find:** unit IDs that answer, address ranges that can be read, and, on a serial port, the baud rate and parity.
- **Tools:** device identification (functions 43 and 17), and requests you type yourself.
- **Diagnosis:** a failed request gets a likely reason, such as a wrong framing, a wrong unit, noise or swapped wires.
- **Traffic:** every frame with its time. Select one to see what each byte means.
- **Logging:** values to CSV files in `Documents/OpenLogic/logs`, and a chart of up to six values.
- **Enron Modbus:** 32-bit registers, the event log (register 32) and history archives (registers 701 to 799).
- **Serial extras:** RTS control for converters and radios, echo removal and two-byte unit IDs.

### Saving register lists

"Save" at the top stores the whole session: connection, polls and register lists. "Save list" stores one register list as a CSV file, and "Open list" adds one from a file, so that you can reuse it for other devices or prepare it in a spreadsheet:

```csv
Label,Unit ID,Table,Address (40001 style),Type,Characters,Byte order,Factor,Offset,Unit
Tank level,1,Holding register,40001,Unsigned 16,,ABCD,0.1,0,m
Flow,1,Holding register,40011,Float 32,,CDAB,1,0,m³/h
Pump running,1,Coil,00001,Bit,,,,,
```

Only the address column is required. Name it `Address (0-based)`, `Address (1-based)` or `Address (40001 style)`; with just `Address`, the numbers are read in the style that the program is set to. The file does not store the repeat time.

## Serial slave

- **Data blocks:** any number, in all four tables, per unit ID if needed. Edit values while the slave runs, and see what masters write.
- **Signals:** noise, ramp, sine wave, random, counter and toggle.
- **Faults:** delays, missing replies, damaged replies and refusals, each with its own chance.
- **Request check:** shows which step a master's request failed: frame, unit, function, address or value.
- **Shared bus:** requests and replies of other RTU devices on the same line appear in the traffic list.
- **Functions:** 01 to 08 (08 as loopback only), 15, 16, 17, 22, 23 and 43/14.

## Command line

| Option | Meaning |
|---|---|
| `-config file.json` | Load a saved configuration |
| `-headless` | Do not open a window, and keep running |
| `-listen 0.0.0.0:8502` | Make the interface reachable from other computers. It uses plain HTTP, so do this only on a trusted network |
| `-token text` | Fix the access token in the link `http://computer:8502/?t=text`. Set it for headless use on Windows, where the program prints nothing |
| `-version` | Print the version |

Sessions are saved automatically in `%AppData%\OpenLogic` or `~/.config/OpenLogic`.

## Build

Install Go, then run `go build ./cmd/...`, or `scripts/build.sh 0.1.0` for all release archives. `go test ./...` runs the tests; those for serial ports need `socat` and are skipped without it.

## License

MIT, see [LICENSE](LICENSE). Included components are listed in [THIRD-PARTY.md](THIRD-PARTY.md).
