## gogsmmodem: Go library for GSM modems

[![Build Status](https://travis-ci.org/barnybug/gogsmmodem.svg?branch=master)](https://travis-ci.org/barnybug/gogsmmodem)

Go library for the sending and receiving SMS messages through a GSM modem.

### Tested devices
- ZTE MF110/MF627/MF636

### Installation
Run:

    go get github.com/mkke/gogsmmodem

### Usage
The caller opens the serial port, with any library that returns an
`io.ReadWriteCloser`, and passes it to `New`. Example:

```go

package main

import (
    "fmt"

    "go.bug.st/serial"

    "github.com/mkke/gogsmmodem"
)

func main() {
    port, err := serial.Open("/dev/ttyUSB1", &serial.Mode{BaudRate: 115200})
    if err != nil {
        panic(err)
    }
    modem, err := gogsmmodem.New(port, true)
    if err != nil {
        port.Close()
        panic(err)
    }

    for packet := range modem.OOB {
        fmt.Printf("%#v\n", packet)
        switch p := packet.(type) {
        case gogsmmodem.MessageNotification:
            fmt.Println("Message notification:", p)
            msg, err := modem.GetMessage(p.Index)
            if err == nil {
                fmt.Printf("Message from %s: %s\n", msg.Telephone, msg.Body)
                modem.DeleteMessage(p.Index)
            }
        }
    }
}
```

### Changelog
0.10.0

- Each command of `New` waits `StartTimeout` for its answer.
- `Revision` returns the firmware version (`AT+CGMR`). An answer made of
  lines of text without a command name arrives as `Text`.

0.9.0

- The first command of `New` waits `StartTimeout` (2 minutes) for its
  answer: a Huawei ME906s answers it only about 80 seconds after its port
  appears.

0.8.0

- `New` sends `AT` instead of `ATZ`, and each of its commands waits
  `CommandTimeout`. `InitTimeout` is gone.

0.7.0

- The reports wait in a queue until the caller reads `OOB`. A modem that
  sent more reports than `OOB` holds before `New` returned stopped `New`
  with `ErrTimeout`.

0.6.0

- `RFSwitch` and `SetRFSwitch` read and set the radio switches of a Huawei
  modem (`AT^RFSWITCH`), and its `^RFSWITCH` reports arrive on `OOB`.
- The answer to a Huawei `^` command reaches its caller.
- `CommandTimeout` is 30 seconds, and `MessageTimeout` (60 seconds) bounds
  `+CMGS`, as Huawei's ME906s application guide recommends.

0.5.0

- `CSRegistration`, `EPSRegistration`, `Operator` and `SignalQuality`
  return the answers to `AT+CREG?`, `AT+CEREG?`, `AT+COPS?` and `AT+CSQ`.
- `+CREG` and `+CEREG` reports the modem sends on its own arrive on `OOB`
  as `Registration`.
- `Restart` writes `AT+CFUN=1,1` to a port, which restarts the modem.
- `New` writes ESC before `ATZ`, which cancels a text entry the modem
  still waits in, and drops the answers that arrive within a second.
- `InitTimeout` (10 seconds) bounds each command `New` sends.

0.4.0

- `SendMessage` waits for the modem's `> ` prompt before it sends the
  body, and returns the `*ModemError` of a modem that refuses `+CMGS`
  without sending the body.

0.3.0

- A command the modem does not answer within `CommandTimeout` returns
  `ErrTimeout`, and the `Modem` stops reading the port and closes `OOB`.

0.2.0

- `New` takes a port the caller has opened.
- A command the modem refuses returns a `*ModemError` with the `+CME` or
  `+CMS` code.
- `Close` stops the goroutine that reads the port, and a second `Close`
  returns nil.
- A command after `Close`, or after a failed read from the port, returns
  `ErrClosed`.
- A failed read from the port closes `OOB`.

0.1.0

- First release
