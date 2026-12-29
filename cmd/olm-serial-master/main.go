// Command olm-serial-master reads and writes Modbus RTU and ASCII devices.
package main

import "github.com/K0I05/OpenLogic/internal/master"

func main() { master.Main("OpenLogic Modbus Serial Master", "olm-serial-master", "serial") }
