// Command olm-tcp-client reads and writes Modbus devices over TCP/IP.
package main

import "github.com/K0I05/OpenLogic/internal/master"

func main() { master.Main("OpenLogic Modbus TCP Client", "olm-tcp-client", "tcp") }
