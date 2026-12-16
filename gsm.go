// Package gogsmmodem sends and receives SMS messages through a GSM modem
// that takes AT commands in text mode. New initialises the modem on a port
// the caller has opened. The reports the modem sends without a command, such
// as a new-message notification, arrive on Modem.OOB.
//
// One goroutine per Modem reads the port and writes the commands. It stops
// on Close, on the first failed read from the port, and when a command gets
// no answer within CommandTimeout, MessageTimeout for +CMGS, or
// StartTimeout for a command of New.
// It then closes OOB, so a caller ranging over OOB sees the end of the modem
// in each case. A command after that returns ErrClosed.
//
// The reports wait in a queue until the caller reads OOB, so a command does
// not wait for a reader of OOB. A modem that has just started sends many
// reports before New returns, and the caller reads OOB only after it.
//
// New first writes ESC, which cancels a text entry an earlier process left
// the modem in, and then waits a second. It then sends AT every
// probeInterval until the modem answers one: a modem on a reopened USB port
// can lose the first packet it sends, which is then the answer to AT.
package gogsmmodem

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"
)

// CommandTimeout bounds the wait for the answer to one command, and
// MessageTimeout the wait for the answer to +CMGS, which waits for the
// network to take the message. Huawei's ME906s application guide
// recommends these values (section 1.3.3).
const (
	CommandTimeout = 30 * time.Second
	MessageTimeout = time.Minute
)

// StartTimeout bounds the wait for the answer to each command of New, and
// the time New sends AT until the modem answers one.
const StartTimeout = 2 * time.Minute

// commandTimeout, messageTimeout and startTimeout are the bounds in force.
// The tests shorten them.
var (
	commandTimeout = CommandTimeout
	messageTimeout = MessageTimeout
	startTimeout   = StartTimeout
)

// cancelSettle is how long New reads and drops the answers to its cancel of
// a text entry, and the late answers to its AT. The tests shorten it.
var cancelSettle = time.Second

// probeInterval is how long New waits for the answer to one AT before it
// sends the next. The tests lengthen it.
var probeInterval = 2 * time.Second

// Modem is a GSM modem that New has initialised. Each method sends one AT
// command and waits for its reply, so a Modem serves one caller at a time.
// OOB carries the reports the modem sends without a command: message
// notifications and service, network and signal status.
type Modem struct {
	OOB   chan Packet
	Debug bool
	port  io.ReadWriteCloser
	rx    chan Packet
	tx    chan string
	// reports carries the reports from listen to forward, which passes
	// them on to OOB.
	reports chan Packet
	// done is closed to stop listen, and stopped is closed when it has.
	done      chan struct{}
	stopped   chan struct{}
	stopOnce  sync.Once
	closeOnce sync.Once
}

// New initialises the modem on port and returns it. The caller opens port
// with the line settings the modem needs, and closes it when New returns an
// error. With debug set, every read from and write to port is logged.
func New(port io.ReadWriteCloser, debug bool) (*Modem, error) {
	if debug {
		port = LogReadWriteCloser{port}
	}
	oob := make(chan Packet, 16)
	rx := make(chan Packet)
	tx := make(chan string)
	modem := &Modem{
		OOB:     oob,
		Debug:   debug,
		port:    port,
		rx:      rx,
		tx:      tx,
		reports: make(chan Packet),
		done:    make(chan struct{}),
		stopped: make(chan struct{}),
	}
	go forward(modem.reports, oob)
	// run send/receive goroutine
	go modem.listen()

	if err := modem.init(); err != nil {
		// The port stays open for the caller to close. Closing it ends a
		// write that listen is blocked in and the read that lineChannel's
		// goroutine is blocked in, so New does not wait for them.
		modem.stop()
		return nil, err
	}
	return modem, nil
}

// forward passes the reports from in to out in order, and holds those that
// out has no room for, so a send on in never waits for a reader of out.
// When in is closed, it puts the reports it holds on out while out has
// room, drops the rest, and closes out.
func forward(in <-chan Packet, out chan<- Packet) {
	defer close(out)
	var queue []Packet
	for {
		// A nil channel never takes a send, so with an empty queue only
		// the receive can happen.
		var send chan<- Packet
		var next Packet
		if len(queue) > 0 {
			send, next = out, queue[0]
		}
		select {
		case p, ok := <-in:
			if !ok {
				for _, p := range queue {
					select {
					case out <- p:
					default:
						return
					}
				}
				return
			}
			queue = append(queue, p)
		case send <- next:
			queue[0] = nil
			queue = queue[1:]
		}
	}
}

// stop tells listen to stop, without waiting for it.
func (self *Modem) stop() {
	self.stopOnce.Do(func() { close(self.done) })
}

// Close stops the goroutine that reads the port, closes the port and returns
// the error of closing it. It returns once that goroutine has stopped. The
// packets already on OOB stay readable, and OOB is closed after them. A
// command after Close returns ErrClosed, and a second Close returns nil.
func (self *Modem) Close() error {
	var err error
	self.closeOnce.Do(func() {
		self.stop()
		// Closing the port ends a write that listen is blocked in.
		err = self.port.Close()
	})
	<-self.stopped
	return err
}

// Commands

// GetMessage by index n from memory.
func (self *Modem) GetMessage(n int) (*Message, error) {
	packet, err := self.send("+CMGR", n)
	if err != nil {
		return nil, err
	}
	if msg, ok := packet.(Message); ok {
		return &msg, nil
	}
	return nil, errors.New("Message not found")
}

// ListMessages stored in memory. Filter should be "ALL", "REC UNREAD", "REC READ", etc.
func (self *Modem) ListMessages(filter string) (*MessageList, error) {
	packet, err := self.send("+CMGL", filter)
	if err != nil {
		return nil, err
	}
	res := MessageList{}
	if _, ok := packet.(OK); ok {
		// empty response
		return &res, nil
	}

	// The messages after the first get a deadline of their own.
	deadline := time.NewTimer(commandTimeout)
	defer deadline.Stop()
	for {
		if msg, ok := packet.(Message); ok {
			res = append(res, msg)
			if msg.Last {
				break
			}
		} else {
			return nil, errors.New("Unexpected error")
		}

		if packet, err = self.receive(deadline.C); err != nil {
			return nil, err
		}
	}
	return &res, nil
}

// SupportedStorageAreas returns the message storage areas the modem offers
// for reading, writing and receiving. It returns an error when the modem
// answers with something other than that list.
func (self *Modem) SupportedStorageAreas() (*StorageAreas, error) {
	packet, err := self.send("+CPMS", "?")
	if err != nil {
		return nil, err
	}
	if msg, ok := packet.(StorageAreas); ok {
		return &msg, nil
	}
	return nil, errors.New("Unexpected response type")
}

// DeleteMessage deletes the message at index n from the storage area.
func (self *Modem) DeleteMessage(n int) error {
	_, err := self.send("+CMGD", n)
	return err
}

// SendMessage sends body as a text message to telephone. A character of body
// that the GSM 03.38 alphabet does not hold is left out.
func (self *Modem) SendMessage(telephone, body string) error {
	enc := gsmEncode(body)
	_, err := self.sendBody("+CMGS", enc, telephone)
	return err
}

// CSRegistration returns the +CREG answer: the modem's registration for
// circuit-switched service, which carries text messages.
func (self *Modem) CSRegistration() (Registration, error) {
	return self.registration("+CREG")
}

// EPSRegistration returns the +CEREG answer: the modem's registration for
// LTE packet service.
func (self *Modem) EPSRegistration() (Registration, error) {
	return self.registration("+CEREG")
}

// registration sends the read form of cmd, +CREG or +CEREG, and returns its
// answer.
func (self *Modem) registration(cmd string) (Registration, error) {
	packet, err := self.send(cmd + "?")
	if err != nil {
		return Registration{}, err
	}
	if r, ok := packet.(Registration); ok {
		return r, nil
	}
	return Registration{}, fmt.Errorf("gogsmmodem: AT%s?: %#v instead of the registration", cmd, packet)
}

// Operator returns the +COPS answer: the network the modem is on.
func (self *Modem) Operator() (Operator, error) {
	packet, err := self.send("+COPS?")
	if err != nil {
		return Operator{}, err
	}
	if o, ok := packet.(Operator); ok {
		return o, nil
	}
	return Operator{}, fmt.Errorf("gogsmmodem: AT+COPS?: %#v instead of the operator", packet)
}

// SignalQuality returns the +CSQ answer: the received signal strength and
// the bit error rate.
func (self *Modem) SignalQuality() (SignalQuality, error) {
	packet, err := self.send("+CSQ")
	if err != nil {
		return SignalQuality{}, err
	}
	if q, ok := packet.(SignalQuality); ok {
		return q, nil
	}
	return SignalQuality{}, fmt.Errorf("gogsmmodem: AT+CSQ: %#v instead of the signal quality", packet)
}

// Revision returns the +CGMR answer: the modem's firmware version.
func (self *Modem) Revision() (string, error) {
	packet, err := self.send("+CGMR")
	if err != nil {
		return "", err
	}
	if t, ok := packet.(Text); ok {
		return strings.Join(t.Lines, " "), nil
	}
	return "", fmt.Errorf("gogsmmodem: AT+CGMR: %#v instead of the revision", packet)
}

// RFSwitch returns the ^RFSWITCH answer of a Huawei modem: the state of its
// radio switches.
func (self *Modem) RFSwitch() (RFSwitch, error) {
	packet, err := self.send("^RFSWITCH?")
	if err != nil {
		return RFSwitch{}, err
	}
	if s, ok := packet.(RFSwitch); ok {
		return s, nil
	}
	return RFSwitch{}, fmt.Errorf("gogsmmodem: AT^RFSWITCH?: %#v instead of the switch state", packet)
}

// SetRFSwitch sets the radio's software switch of a Huawei modem with
// AT^RFSWITCH, and returns the modem's error. The modem stores the setting
// and powers on with it. On, it equals AT+CFUN=1, and off AT+CFUN=0.
func (self *Modem) SetRFSwitch(on bool) error {
	state := 0
	if on {
		state = 1
	}
	_, err := self.send("^RFSWITCH", state)
	return err
}

// Restart writes AT+CFUN=1,1 to port, which restarts the modem as a power
// cycle does, and returns the error of the write. It reads no answer: the
// modem leaves its bus while it restarts, so its port fails, and the port
// can come back under another device path. Restart takes a port that no
// Modem reads, such as one New failed on.
func Restart(port io.Writer) error {
	_, err := io.WriteString(port, formatCommand("+CFUN", 1, 1))
	return err
}

// parseRegistration returns the Registration of a +CREG or +CEREG line. An
// answer starts with the report setting <n> before <stat>, and a report the
// modem sends on its own starts with <stat>. The field after <stat> is a
// quoted area code, so a second field that is a number marks an answer.
func parseRegistration(command string, args []any) Registration {
	if len(args) >= 2 {
		if _, ok := args[1].(int); ok {
			args = args[1:]
		}
	}
	return Registration{
		Command: command,
		State:   intArg(args, 0),
		Area:    textArg(args, 1),
		Cell:    textArg(args, 2),
		AcT:     intArg(args, 3),
	}
}

// intArg returns args[i] when it is a number, and -1 otherwise.
func intArg(args []any, i int) int {
	if i < len(args) {
		if n, ok := args[i].(int); ok {
			return n
		}
	}
	return -1
}

// textArg returns args[i] as text, and "" when args has no field i.
func textArg(args []any, i int) string {
	if i < len(args) {
		return fmt.Sprint(args[i])
	}
	return ""
}

// lineChannel returns the lines read from r, without their line ends and
// without empty lines. The prompt "> " is a line of its own once nothing
// follows it, as the modem sends it without a line end. The channel is
// closed after the first read error, or when done is closed.
func lineChannel(r io.Reader, done <-chan struct{}) <-chan string {
	ret := make(chan string)
	go func() {
		defer close(ret)
		buffer := bufio.NewReader(r)
		var line []byte
		// emit sends the pending line without its line end. A modem ends
		// a line with CRLF, and some adapters with LF alone.
		emit := func() bool {
			s := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
			line = line[:0]
			if s == "" {
				return true
			}
			select {
			case ret <- s:
				return true
			case <-done:
				return false
			}
		}
		for {
			b, err := buffer.ReadByte()
			if err != nil {
				// bufio reports ErrNoProgress after 100 reads that
				// returned no data and no error, which is what a port
				// with a read timeout returns on an idle line.
				if err == io.ErrNoProgress {
					continue
				}
				emit()
				return
			}
			line = append(line, b)
			// The prompt is complete when nothing has come after it.
			prompt := buffer.Buffered() == 0 && string(line) == "> "
			if b == '\n' || prompt {
				if !emit() {
					return
				}
			}
		}
	}()
	return ret
}

// reQuestion finds the name of a standard (+) or Huawei (^) command, which
// starts the lines of its answer.
var reQuestion = regexp.MustCompile(`AT([+^][A-Z]+)`)

func isFinalStatus(status string) bool {
	return status == "OK" ||
		status == "ERROR" ||
		strings.Contains(status, "+CMS ERROR") ||
		strings.Contains(status, "+CME ERROR")
}

func parsePacket(status, header, body string) Packet {
	if header == "" && isFinalStatus(status) {
		if status == "OK" {
			return OK{}
		} else {
			return ERROR{Status: status}
		}
	}

	ls := strings.SplitN(header, ":", 2)
	if len(ls) != 2 {
		return UnknownPacket{header, []any{}}
	}
	uargs := strings.TrimSpace(ls[1])
	args := unquotes(uargs)
	switch ls[0] {
	case "+ZUSIMR":
		// message storage unset nag, ignore
		return nil
	case "+ZPASR":
		return ServiceStatus{args[0].(string)}
	case "+ZDONR":
		return NetworkStatus{args[0].(string)}
	case "^RSSI":
		return RSSIStatus{args[0].(int)}
	case "^HCSQ":
		switch len(args) {
		case 2:
			return SignalStatus{args[0].(string), args[1].(int), 0, 0, 0}
		case 3:
			return SignalStatus{args[0].(string), args[1].(int), args[2].(int), 0, 0}
		case 4:
			return SignalStatus{args[0].(string), args[1].(int), args[2].(int), args[3].(int), 0}
		default:
			return SignalStatus{args[0].(string), args[1].(int), args[2].(int), args[3].(int), args[4].(int)}
		}
	case "+CMTI":
		return MessageNotification{args[0].(string), args[1].(int)}
	case "+CREG", "+CEREG":
		return parseRegistration(ls[0], args)
	case "+COPS":
		return Operator{intArg(args, 0), intArg(args, 1), textArg(args, 2), intArg(args, 3)}
	case "+CSQ":
		return SignalQuality{intArg(args, 0), intArg(args, 1)}
	case "^RFSWITCH":
		return RFSwitch{Software: intArg(args, 0) == 1, Hardware: intArg(args, 1) == 1}
	case "+CSCA":
		return SMSCAddress{args}
	case "+CMGR":
		return Message{Status: args[0].(string), Telephone: args[1].(string),
			Timestamp: parseTime(args[3].(string)), Body: body}
	case "+CMGL":
		return Message{
			Index:     args[0].(int),
			Status:    args[1].(string),
			Telephone: args[2].(string),
			Timestamp: parseTime(args[4].(string)),
			Body:      body,
			Last:      status != "",
		}
	case "+CPMS":
		s := uargs
		if strings.HasPrefix(s, "(") {
			// query response
			// ("A","B","C"),("A","B","C"),("A","B","C")
			s = strings.TrimPrefix(s, "(")
			s = strings.TrimSuffix(s, ")")
			areas := strings.SplitN(s, "),(", 3)
			return StorageAreas{
				stringsUnquotes(areas[0]),
				stringsUnquotes(areas[1]),
				stringsUnquotes(areas[2]),
			}
		} else {
			// set response
			// 0,100,0,100,0,100
			// get ints
			var iargs []int
			for _, arg := range args {
				if iarg, ok := arg.(int); ok {
					iargs = append(iargs, iarg)
				}
			}
			if len(iargs) == 6 {
				return StorageInfo{
					iargs[0], iargs[1], iargs[2], iargs[3], iargs[4], iargs[5],
				}
			} else if len(iargs) == 4 {
				return StorageInfo{
					iargs[0], iargs[1], iargs[2], iargs[3], 0, 0,
				}
			}
			break

		}
	case "":
		if status == "OK" {
			return OK{}
		} else {
			return ERROR{Status: status}
		}
	}
	return UnknownPacket{ls[0], args}
}

// listen reads the port and writes the commands from tx until done is closed
// or a read from the port fails. Each send it makes also waits on done, so
// Close never waits for a reader of rx or OOB. It closes reports, which makes
// forward close OOB, and then stopped when it returns.
func (self *Modem) listen() {
	defer close(self.stopped)
	defer close(self.reports)
	in := lineChannel(self.port, self.done)
	var echo, last, header, body string
	// text holds the lines of an answer that has no command name, such as
	// the answer to +CGMR.
	var text []string
	for {
		select {
		case <-self.done:
			return
		case line, ok := <-in:
			if !ok {
				return
			}
			if line == echo {
				continue // ignore echo of command
			} else if last != "" && startsWith(line, last) {
				if header != "" {
					// first of multiple responses (eg CMGL)
					packet := parsePacket("", header, body)
					select {
					case self.rx <- packet:
					case <-self.done:
						return
					}
				}
				header = line
				body = ""
			} else if isFinalStatus(line) {
				packet := parsePacket(line, header, body)
				if _, ok := packet.(OK); ok && len(text) > 0 {
					packet = Text{Lines: text}
				}
				text = nil
				select {
				case self.rx <- packet:
				case <-self.done:
					return
				}
				header = ""
				body = ""
				// The command has its answer, so a later line that starts
				// with its name is a report the modem sends on its own.
				last = ""
			} else if header != "" {
				// the body following a header. The reader strips each
				// line end, so the lines of a body are joined with "\n".
				if body != "" {
					body += "\n"
				}
				body += line
			} else if last != "" && !startsWith(line, "+") && !startsWith(line, "^") && line != "> " {
				// A line without a command name while a command waits is
				// its answer. A report the modem sends on its own starts
				// with + or ^.
				text = append(text, line)
			} else if line == "> " {
				// the modem waits for the body of the command
				select {
				case self.rx <- Prompt{}:
				case <-self.done:
					return
				}
			} else {
				// OOB packet
				p := parsePacket("OK", line, "")
				if p != nil {
					select {
					case self.reports <- p:
					case <-self.done:
						return
					}
				}
			}
		case line := <-self.tx:
			m := reQuestion.FindStringSubmatch(line)
			if len(m) > 0 {
				last = m[1]
			}
			echo = strings.TrimSuffix(strings.TrimSuffix(line, "\r\n"), "\r");
			self.port.Write([]byte(line))
		}
	}
}

func formatCommand(cmd string, args ...any) string {
	line := "AT" + cmd
	if len(args) > 0 {
		line += "=" + quotes(args)
	}
	line += "\r\n"
	return line
}

// transmit hands line to listen for writing to the port. It returns
// ErrClosed when listen has stopped, and ErrTimeout at deadline.
func (self *Modem) transmit(line string, deadline <-chan time.Time) error {
	select {
	case self.tx <- line:
		return nil
	case <-self.stopped:
		return ErrClosed
	case <-deadline:
		return self.expire()
	}
}

// receive returns the next answer that listen has read. It returns ErrClosed
// when listen has stopped, and ErrTimeout at deadline.
func (self *Modem) receive(deadline <-chan time.Time) (Packet, error) {
	select {
	case packet := <-self.rx:
		return packet, nil
	case <-self.stopped:
		return nil, ErrClosed
	case <-deadline:
		return nil, self.expire()
	}
}

// expire stops listen after a command missed its deadline, and returns
// ErrTimeout. The modem's state is unknown then, and a late answer would be
// taken for the answer to the next command.
func (self *Modem) expire() error {
	self.stop()
	return ErrTimeout
}

// sendBody sends the AT command cmd with args, waits for the modem's prompt,
// then sends body, and returns the modem's answer, as send does. A modem
// that refuses cmd answers with a final status instead of the prompt, and
// sendBody then returns that error without sending body. A modem takes no
// body before its prompt, so a body sent earlier is lost and the command
// never ends.
func (self *Modem) sendBody(cmd string, body string, args ...any) (Packet, error) {
	deadline := time.NewTimer(messageTimeout)
	defer deadline.Stop()
	if err := self.transmit(formatCommand(cmd, args...), deadline.C); err != nil {
		return nil, err
	}
	prompt, err := self.receive(deadline.C)
	if err != nil {
		return nil, err
	}
	if e, ok := prompt.(ERROR); ok {
		return prompt, newModemError(cmd, e.Status)
	} else if _, ok := prompt.(Prompt); !ok {
		return prompt, fmt.Errorf("gogsmmodem: AT%s: %#v instead of the prompt", cmd, prompt)
	}
	if err := self.transmit(body+"\x1a", deadline.C); err != nil {
		return nil, err
	}
	response, err := self.receive(deadline.C)
	if err != nil {
		return nil, err
	}
	if e, ok := response.(ERROR); ok {
		return response, newModemError(cmd, e.Status)
	}
	return response, nil
}

// send sends the AT command cmd with args and returns the modem's answer, as
// sendWithin does with commandTimeout.
func (self *Modem) send(cmd string, args ...any) (Packet, error) {
	return self.sendWithin(commandTimeout, cmd, args...)
}

// sendWithin sends the AT command cmd with args and returns the modem's
// answer. An answer of ERROR, +CME ERROR or +CMS ERROR comes back as a
// *ModemError, and a Modem whose reader has stopped returns ErrClosed.
// Without an answer within bound it returns ErrTimeout and stops the reader.
func (self *Modem) sendWithin(bound time.Duration, cmd string, args ...any) (Packet, error) {
	deadline := time.NewTimer(bound)
	defer deadline.Stop()
	if err := self.transmit(formatCommand(cmd, args...), deadline.C); err != nil {
		return nil, err
	}
	response, err := self.receive(deadline.C)
	if err != nil {
		return nil, err
	}
	if e, ok := response.(ERROR); ok {
		return response, newModemError(cmd, e.Status)
	}
	return response, nil
}

// cancelInput writes ESC, which ends a text entry the modem may wait in
// after a +CMGS prompt without sending the text. A modem in command mode
// ignores it. The answers that arrive within cancelSettle are dropped, so
// the answer to a cancelled entry is not taken for the answer to AT.
func (self *Modem) cancelInput() error {
	settle := time.NewTimer(cancelSettle)
	defer settle.Stop()
	if err := self.transmit("\x1b", settle.C); err != nil {
		return err
	}
	return self.dropAnswers(settle.C)
}

// dropAnswers reads and drops the answers that listen passes on until done
// fires. It returns nil then, and ErrClosed when listen stops first.
func (self *Modem) dropAnswers(done <-chan time.Time) error {
	for {
		select {
		case <-self.rx:
		case <-self.stopped:
			return ErrClosed
		case <-done:
			return nil
		}
	}
}

// probe sends AT every probeInterval until the modem answers one, and then
// drops the answers that arrive within cancelSettle, which belong to an
// earlier AT. It returns ErrClosed when listen stops, and ErrTimeout when no
// AT is answered within startTimeout.
func (self *Modem) probe() error {
	deadline := time.NewTimer(startTimeout)
	defer deadline.Stop()
	for {
		if err := self.transmit(formatCommand(""), deadline.C); err != nil {
			return err
		}
		next := time.NewTimer(probeInterval)
		select {
		case <-self.rx:
			next.Stop()
			settle := time.NewTimer(cancelSettle)
			defer settle.Stop()
			return self.dropAnswers(settle.C)
		case <-self.stopped:
			next.Stop()
			return ErrClosed
		case <-deadline.C:
			next.Stop()
			return self.expire()
		case <-next.C:
		}
	}
}

// init cancels a text entry the modem may wait in, checks that the modem
// answers, and sets it up for text messages. It sends AT rather than ATZ:
// a Huawei ME906s attached to the network left ATZ without an answer for
// more than 10 seconds, and init sets every value it relies on itself.
func (self *Modem) init() error {
	send := func(cmd string, args ...any) (Packet, error) {
		return self.sendWithin(startTimeout, cmd, args...)
	}
	if err := self.cancelInput(); err != nil {
		return err
	}
	if err := self.probe(); err != nil {
		return err
	}
	log.Println("Modem answers")
	// turn off echo
	if _, err := send("E0"); err != nil {
		return err
	}
	log.Println("Echo off")
	// use combined storage (MT)
	msg, err := send("+CPMS", "SM", "SM", "SM")
	if err != nil {
		msg, err = send("+CPMS", "SM", "SM")
		if err != nil {
			return err
		}
	}
	sinfo := msg.(StorageInfo)
	log.Printf("Set SMS Storage: %d/%d used\n", sinfo.UsedSpace1, sinfo.MaxSpace1)
	// set SMS text mode - easiest to implement. Ignore response which is
	// often a benign error.
	send("+CMGF", 1)

	log.Println("Set SMS routing mode");
	r, err := send("+CNMI", 0, 1, 0, 1, 1);
	if err != nil {
		return err
	}

	log.Println("Set SMS text mode")
	// get SMSC
	// the modem complains if SMSC has not been set, but stores it correctly, so
	// query for stored value, then send a set from the query response.
	r, err = send("+CSCA?")
	if err != nil {
		return err
	}
	smsc := r.(SMSCAddress)
	log.Println("Got SMSC:", smsc.Args)
	r, err = send("+CSCA", smsc.Args...)
	if err != nil {
		return err
	}
	log.Println("Set SMSC to:", smsc.Args)
	return nil
}
