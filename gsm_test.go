package gogsmmodem

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"reflect"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	cancelSettle = 10 * time.Millisecond
	// A replay expects each write, so New must not repeat AT in a test
	// that does not ask for it.
	probeInterval = time.Minute
	os.Exit(m.Run())
}

// withProbeInterval sets probeInterval to d until the test ends.
func withProbeInterval(t *testing.T, d time.Duration) {
	t.Helper()
	prev := probeInterval
	probeInterval = d
	t.Cleanup(func() { probeInterval = prev })
}

// A modem that loses its answer to the first AT answers the next one, and
// New finishes.
func TestInitRepeatsAT(t *testing.T) {
	withProbeInterval(t, 20*time.Millisecond)
	replay := appendLists([]string{"->\x1b", "->AT\r\n"}, initReplay[1:])
	modem, err := New(NewMockSerialPort(replay), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	modem.Close()
}

// When the answers to two AT arrive together, New drops the second rather
// than taking it for the answer to ATE0.
func TestInitDropsLateAnswer(t *testing.T) {
	withProbeInterval(t, 20*time.Millisecond)
	replay := appendLists(
		[]string{"->\x1b", "->AT\r\n", "->AT\r\n", "<-\r\nOK\r\n", "<-\r\nOK\r\n"},
		initReplay[3:])
	modem, err := New(NewMockSerialPort(replay), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	modem.Close()
}

var initReplay = []string{
	"->\x1b",
	"->AT\r\n",
	"<-\r\nOK\r\n",
	"->ATE0\r\n",
	"<-ATE0\n",
	"<-\r\nOK\r\n",
	"->AT+CPMS=\"SM\",\"SM\",\"SM\"\r\n",
	"<-\r\n+CPMS: 50,50,50,50,50,50\r\nOK\n\n",
	"->AT+CMGF=1\r\n",
	"<-\r\nOK\r\n",
	"->AT+CNMI=0,1,0,1,1\r\n",
	"<-\r\nOK\r\n",
	"->AT+CSCA?\r\n",
	"<-\r\n+CSCA: \"+447802092035\",145\r\nOK\r\n",
	"->AT+CSCA=\"+447802092035\",145\r\n",
	"<-\r\nOK\r\n",
}

func appendLists(ls ...[]string) []string {
	size := 0
	for _, l := range ls {
		size += len(l)
	}
	ret := make([]string, size)
	off := ret
	for _, l := range ls {
		copy(off, l)
		off = off[len(l):]
	}
	return ret
}

func TestInit(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}
	modem.Close()
}

// assertOOBCommands reads commands from modem.OOB in order, closes modem, and
// checks that OOB then closes without a further packet.
func assertOOBCommands(t *testing.T, modem *Modem, commands []Packet) {
	t.Helper()
	for _, want := range commands {
		select {
		case got, ok := <-modem.OOB:
			if !ok {
				t.Fatalf("OOB closed, expected: %#v", want)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("Expected: %#v, got: %#v", want, got)
			}
		case <-time.After(time.Second):
			t.Fatalf("no packet on OOB, expected: %#v", want)
		}
	}
	modem.Close()
	for extra := range modem.OOB {
		t.Errorf("Unexpected extra command: %#v", extra)
	}
}

var oobReplay = []string{
	"<-\r\n+ZUSIMR:2\r\n",
	"<-\r\n+ZPASR: \"No Service\"\r\n",
	"<-\r\n+ZDONR: \"O2-UK\",234,10,\"CS_PS\",\"ROAM_OFF\"\r\n",
	"<-\r\n+ZPASR: \"EDGE\"\r\n",
	"<-\r\n+ZPASR: \"UMTS\"\r\n",
	"<-\r\nDODGY\r\n",
	"<-\r\n+ZZZ: \"A\"\r\n",
}

var oobCommands = []Packet{
	ServiceStatus{"No Service"},
	NetworkStatus{"O2-UK"},
	ServiceStatus{"EDGE"},
	ServiceStatus{"UMTS"},
	UnknownPacket{"DODGY", []any{}},
	UnknownPacket{"+ZZZ", []any{"A"}},
}

func TestOOB(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(oobReplay, initReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}
	assertOOBCommands(t, modem, oobCommands)
}

var receivedReplay = []string{
	"<-\r\n+CMTI: \"SM\",5\r\n",
}

var receivedCommands = []Packet{
	MessageNotification{"SM", 5},
}

func TestIncoming(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, receivedReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}
	assertOOBCommands(t, modem, receivedCommands)
}

// A modem that has just started sends more reports than OOB holds before
// New returns. New still finishes, and OOB carries every report in order.
func TestNewWithManyReports(t *testing.T) {
	var replay []string
	var want []Packet
	for i := 0; i < 40; i++ {
		replay = append(replay, fmt.Sprintf("<-\r\n+CMTI: \"SM\",%d\r\n", i))
		want = append(want, MessageNotification{"SM", i})
	}
	modem, err := New(NewMockSerialPort(appendLists(replay, initReplay)), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	assertOOBCommands(t, modem, want)
}

// A Close while listen waits to put a packet on a full OOB returns, and OOB
// then closes after the packets it holds.
func TestCloseStopsListen(t *testing.T) {
	// More reports than OOB holds.
	var replay []string
	for i := 0; i < 20; i++ {
		replay = append(replay, "<-\r\n+CMTI: \"SM\",5\r\n")
	}
	modem, err := New(NewMockSerialPort(appendLists(initReplay, replay)), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	for deadline := time.Now().Add(time.Second); len(modem.OOB) < cap(modem.OOB); {
		if time.Now().After(deadline) {
			t.Fatalf("OOB holds %d packets, want %d", len(modem.OOB), cap(modem.OOB))
		}
		time.Sleep(time.Millisecond)
	}
	closed := make(chan error)
	go func() { closed <- modem.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Errorf("Close() = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not return")
	}
	for range modem.OOB {
	}
	if err := modem.Close(); err != nil {
		t.Errorf("second Close() = %v", err)
	}
	if _, err := modem.GetMessage(1); err != ErrClosed {
		t.Errorf("GetMessage after Close: err = %v, want ErrClosed", err)
	}
}

// withCommandTimeout sets commandTimeout to d until the test ends.
func withCommandTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	prev := commandTimeout
	commandTimeout = d
	t.Cleanup(func() { commandTimeout = prev })
}

// A modem that does not answer AT makes New return ErrTimeout after
// startTimeout.
func TestInitTimeout(t *testing.T) {
	prev := startTimeout
	startTimeout = 20 * time.Millisecond
	t.Cleanup(func() { startTimeout = prev })
	port := NewMockSerialPort([]string{"->\x1b", "->AT\r\n"})
	start := time.Now()
	if _, err := New(port, false); err != ErrTimeout {
		t.Errorf("New: err = %v, want ErrTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("New returned after %v, want about startTimeout", elapsed)
	}
	port.Close()
}

// A modem that waits for the text of a message answers the ESC of New, and
// New drops that answer rather than taking it for the answer to AT.
func TestInitCancelsTextEntry(t *testing.T) {
	replay := appendLists([]string{"->\x1b", "<-\r\nOK\r\n"}, initReplay[1:])
	modem, err := New(NewMockSerialPort(replay), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	modem.Close()
}

// A command without an answer returns ErrTimeout and stops listen: OOB
// closes and the next command returns ErrClosed.
func TestCommandTimeout(t *testing.T) {
	withCommandTimeout(t, 20*time.Millisecond)
	modem, err := New(NewMockSerialPort(appendLists(initReplay, []string{"->AT+CMGR=1\r\n"})), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	if _, err := modem.GetMessage(1); err != ErrTimeout {
		t.Errorf("GetMessage: err = %v, want ErrTimeout", err)
	}
	select {
	case _, ok := <-modem.OOB:
		if ok {
			t.Error("Expected: OOB closed, got a packet")
		}
	case <-time.After(time.Second):
		t.Fatal("OOB not closed after a timeout")
	}
	if _, err := modem.GetMessage(1); err != ErrClosed {
		t.Errorf("GetMessage after the timeout: err = %v, want ErrClosed", err)
	}
	if err := modem.Close(); err != nil {
		t.Errorf("Close() = %v", err)
	}
}

// A failed read from the port, as when a USB modem is pulled, stops listen:
// OOB closes and a command returns ErrClosed.
func TestReadErrorClosesOOB(t *testing.T) {
	port := NewMockSerialPort(appendLists(initReplay))
	modem, err := New(port, false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	port.Close()
	select {
	case _, ok := <-modem.OOB:
		if ok {
			t.Error("Expected: OOB closed, got a packet")
		}
	case <-time.After(time.Second):
		t.Fatal("OOB not closed after a read error")
	}
	if _, err := modem.GetMessage(1); err != ErrClosed {
		t.Errorf("GetMessage: err = %v, want ErrClosed", err)
	}
	modem.Close()
}

var messageReplay = []string{
	"->AT+CMGR=1\r\n",
	"<-\r\n+CMGR: \"REC UNREAD\",\"+441234567890\",,\"14/02/01,15:07:43+00\"\r\nHi\r\n\r\nOK\r\n",
}

func TestGetMessage(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, messageReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}

	msg, _ := modem.GetMessage(1)
	expected := Message{0, "REC UNREAD", "+441234567890", time.Date(2014, 2, 1, 15, 7, 43, 0, time.UTC), "Hi", false}
	if *msg != expected {
		t.Errorf("Expected: %#v, got %#v", expected, msg)
	}
	modem.Close()
}

var multiLineMessageReplay = []string{
	"->AT+CMGR=1\r\n",
	"<-\r\n+CMGR: \"REC UNREAD\",\"+441234567890\",,\"14/02/01,15:07:43+00\"\r\nStopped\r\nAux output: OFF\r\nTemperature: 13.0C\r\nBattery voltage: 12.10V\r\n\r\nOK\r\n",
}

func TestGetMessageKeepsLineBreaks(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, multiLineMessageReplay)), true)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	defer modem.Close()

	msg, err := modem.GetMessage(1)
	if err != nil {
		t.Fatal("GetMessage:", err)
	}
	want := "Stopped\nAux output: OFF\nTemperature: 13.0C\nBattery voltage: 12.10V"
	if msg.Body != want {
		t.Errorf("Body = %q, want %q", msg.Body, want)
	}
}

var missingMessageReplay = []string{
	"->AT+CMGR=1\r\n",
	"<-\r\nOK\r\n",
}

func TestGetMissingMessage(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, missingMessageReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}

	_, err = modem.GetMessage(1)
	if fmt.Sprint(err) != "Message not found" {
		t.Errorf("Expected error: %#v, got %#v", err, err)
	}
	modem.Close()
}

// sendMessageReplay answers +CMGS with the prompt as the modem sends it,
// without a line end.
var sendMessageReplay = []string{
	"->AT+CMGS=\"441234567890\"\r\n",
	"<-\r\n> ",
	"->Body\x00\x1a",
	"<-\r\n+CMGS: 7\r\n\r\nOK\r\n",
}

func TestSendMessage(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, sendMessageReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}

	err = modem.SendMessage("441234567890", "Body@")
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}
	modem.Close()
}

// sendRefusedReplay answers +CMGS with an error instead of the prompt and
// expects no body.
var sendRefusedReplay = []string{
	"->AT+CMGS=\"441234567890\"\r\n",
	"<-\r\n+CMS ERROR: 330\r\n",
}

func TestSendMessageRefused(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, sendRefusedReplay)), true)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	defer modem.Close()

	err = modem.SendMessage("441234567890", "Body")
	var me *ModemError
	if !errors.As(err, &me) || !me.CMS || me.Code != 330 {
		t.Errorf("Expected: +CMS ERROR 330, got: %v", err)
	}
}

func TestLineChannelPrompt(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	done := make(chan struct{})
	defer close(done)
	lines := lineChannel(r, done)

	// The port stays open after the prompt, as the modem waits for the body.
	go w.Write([]byte("\r\n> "))
	select {
	case line := <-lines:
		if line != "> " {
			t.Errorf("Expected: %q, got: %q", "> ", line)
		}
	case <-time.After(time.Second):
		t.Error("Expected: the prompt, got: nothing within 1 s")
	}
}

var listMessagesReplay = []string{
	"->AT+CMGL=\"ALL\"\r\n",
	"<-\r\n+CMGL: 0,\"REC UNREAD\",\"+441234567890\",,\"14/02/01,15:07:43+00\"\r\nHi\r\n+CMGL: 1,\"REC READ\",\"+441234567890\",,\"14/02/01,15:07:43+00\"\r\nOla\r\n+CMGL: 2,\"REC UNREAD\",\"+44123456",
	"<-7890\",,\"14/02/01,15:07:43+00\"\r\nJa\r\n\r\nOK\r\n",
}

func TestListMessages(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, listMessagesReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}

	msg, _ := modem.ListMessages("ALL")
	expected := MessageList{
		Message{0, "REC UNREAD", "+441234567890", time.Date(2014, 2, 1, 15, 7, 43, 0, time.UTC), "Hi", false},
		Message{1, "REC READ", "+441234567890", time.Date(2014, 2, 1, 15, 7, 43, 0, time.UTC), "Ola", false},
		Message{2, "REC UNREAD", "+441234567890", time.Date(2014, 2, 1, 15, 7, 43, 0, time.UTC), "Ja", true},
	}
	if len(*msg) != len(expected) {
		t.Errorf("Expected: %#v, got %#v", expected, msg)
	}
	for i, m := range *msg {
		if m != expected[i] {
			t.Errorf("Expected: %#v, got %#v", expected, msg)
		}
	}
	modem.Close()
}

var listMessagesEmptyReplay = []string{
	"->AT+CMGL=\"ALL\"\r\n",
	"<-\r\nOK\r\n",
}

func TestListMessagesEmpty(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, listMessagesEmptyReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}

	msg, err := modem.ListMessages("ALL")
	log.Println("ERROR", err)
	expected := MessageList{}
	if len(*msg) != len(expected) {
		t.Errorf("Expected: %#v, got %#v", expected, msg)
	}
	modem.Close()
}

var networkReplay = []string{
	"->AT+CREG?\r\n",
	"<-\r\n+CREG: 0,1\r\n\r\nOK\r\n",
	"->AT+CEREG?\r\n",
	"<-\r\n+CEREG: 2,1,\"1A2B\",\"01C3D4E5\",7\r\n\r\nOK\r\n",
	"->AT+COPS?\r\n",
	"<-\r\n+COPS: 0,0,\"Telekom.de\",7\r\n\r\nOK\r\n",
	"->AT+CSQ\r\n",
	"<-\r\n+CSQ: 18,99\r\n\r\nOK\r\n",
}

func TestNetworkQueries(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, networkReplay)), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	defer modem.Close()

	if cs, err := modem.CSRegistration(); err != nil {
		t.Errorf("CSRegistration: %v", err)
	} else if want := (Registration{"+CREG", 1, "", "", -1}); cs != want {
		t.Errorf("CSRegistration = %#v, want %#v", cs, want)
	}
	if eps, err := modem.EPSRegistration(); err != nil {
		t.Errorf("EPSRegistration: %v", err)
	} else if want := (Registration{"+CEREG", 1, "1A2B", "01C3D4E5", 7}); eps != want {
		t.Errorf("EPSRegistration = %#v, want %#v", eps, want)
	}
	if op, err := modem.Operator(); err != nil {
		t.Errorf("Operator: %v", err)
	} else if want := (Operator{0, 0, "Telekom.de", 7}); op != want {
		t.Errorf("Operator = %#v, want %#v", op, want)
	}
	if q, err := modem.SignalQuality(); err != nil {
		t.Errorf("SignalQuality: %v", err)
	} else if want := (SignalQuality{18, 99}); q != want {
		t.Errorf("SignalQuality = %#v, want %#v", q, want)
	}
}

// A modem on no network answers +COPS with the mode alone.
func TestOperatorNoNetwork(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, []string{
		"->AT+COPS?\r\n",
		"<-\r\n+COPS: 0\r\n\r\nOK\r\n",
	})), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	defer modem.Close()

	if op, err := modem.Operator(); err != nil {
		t.Errorf("Operator: %v", err)
	} else if want := (Operator{0, -1, "", -1}); op != want {
		t.Errorf("Operator = %#v, want %#v", op, want)
	}
}

// A refused registration query returns the modem's error.
func TestCSRegistrationRefused(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, []string{
		"->AT+CREG?\r\n",
		"<-\r\n+CME ERROR: 10\r\n",
	})), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	defer modem.Close()

	_, err = modem.CSRegistration()
	var me *ModemError
	if !errors.As(err, &me) || me.CMS || me.Code != CMESIMNotInserted {
		t.Errorf("Expected: +CME ERROR 10, got: %v", err)
	}
}

// Registration reports the modem sends on its own arrive on OOB, also
// after an answer to the same command.
func TestRegistrationReports(t *testing.T) {
	replay := appendLists(initReplay, []string{
		"->AT+CREG?\r\n",
		"<-\r\n+CREG: 1,2\r\n\r\nOK\r\n",
		"<-\r\n+CREG: 1\r\n",
		"<-\r\n+CEREG: 1,\"1A2B\",\"01C3D4E5\",7\r\n",
	})
	modem, err := New(NewMockSerialPort(replay), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	if r, err := modem.CSRegistration(); err != nil {
		t.Errorf("CSRegistration: %v", err)
	} else if r.State != RegistrationSearching {
		t.Errorf("CSRegistration = %#v, want state %d", r, RegistrationSearching)
	}
	assertOOBCommands(t, modem, []Packet{
		Registration{"+CREG", 1, "", "", -1},
		Registration{"+CEREG", 1, "1A2B", "01C3D4E5", 7},
	})
}

func TestParseRegistration(t *testing.T) {
	tests := []struct {
		line string
		want Registration
	}{
		{"+CREG: 0,1", Registration{"+CREG", 1, "", "", -1}},
		{"+CREG: 2,5,\"1A2B\",\"01C3\"", Registration{"+CREG", 5, "1A2B", "01C3", -1}},
		{"+CREG: 2,5,\"1A2B\",\"01C3\",7", Registration{"+CREG", 5, "1A2B", "01C3", 7}},
		{"+CREG: 3", Registration{"+CREG", 3, "", "", -1}},
		{"+CREG: 1,\"1A2B\",\"01C3\",7", Registration{"+CREG", 1, "1A2B", "01C3", 7}},
		{"+CEREG: 2,4,,,", Registration{"+CEREG", 4, "", "", -1}},
	}
	for _, tt := range tests {
		if got := parsePacket("OK", tt.line, ""); got != tt.want {
			t.Errorf("parsePacket(%q) = %#v, want %#v", tt.line, got, tt.want)
		}
	}
}

func TestRegistrationIsRegistered(t *testing.T) {
	for state := -1; state <= 8; state++ {
		r := Registration{Command: "+CREG", State: state}
		want := state == RegistrationHome || state == RegistrationRoaming ||
			state == RegistrationSMSOnlyHome || state == RegistrationSMSOnlyRoaming
		if got := r.IsRegistered(); got != want {
			t.Errorf("%v: IsRegistered() = %v, want %v", r, got, want)
		}
	}
	if got := (Registration{Command: "+CREG", State: 2}).String(); got != "+CREG: 2 (searching)" {
		t.Errorf("String() = %q", got)
	}
}

// A Huawei modem answers ^RFSWITCH with both switches, takes a new state of
// the software switch, and reports a change on OOB.
func TestRFSwitch(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, []string{
		"->AT^RFSWITCH?\r\n",
		"<-\r\n^RFSWITCH: 0,1\r\n\r\nOK\r\n",
		"->AT^RFSWITCH=1\r\n",
		"<-\r\nOK\r\n",
		"<-\r\n^RFSWITCH: 1,1\r\n",
	})), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	s, err := modem.RFSwitch()
	if err != nil {
		t.Fatalf("RFSwitch: %v", err)
	}
	if want := (RFSwitch{Software: false, Hardware: true}); s != want || s.IsOn() {
		t.Errorf("RFSwitch = %#v (on %v), want %#v, off", s, s.IsOn(), want)
	}
	if err := modem.SetRFSwitch(true); err != nil {
		t.Errorf("SetRFSwitch: %v", err)
	}
	assertOOBCommands(t, modem, []Packet{RFSwitch{Software: true, Hardware: true}})
}

// A message the network does not take within messageTimeout returns
// ErrTimeout.
func TestSendMessageTimeout(t *testing.T) {
	prev := messageTimeout
	messageTimeout = 20 * time.Millisecond
	t.Cleanup(func() { messageTimeout = prev })
	modem, err := New(NewMockSerialPort(appendLists(initReplay, []string{
		"->AT+CMGS=\"441234567890\"\r\n",
		"<-\r\n> ",
		"->Body\x1a",
	})), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	defer modem.Close()
	if err := modem.SendMessage("441234567890", "Body"); err != ErrTimeout {
		t.Errorf("SendMessage: err = %v, want ErrTimeout", err)
	}
}

// The firmware version arrives as a line of text without a command name,
// and a report the modem sends meanwhile still goes to OOB.
func TestRevision(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, []string{
		"->AT+CGMR\r\n",
		"<-\r\n^RSSI: 16\r\n\r\n11.617.00.00.11\r\n\r\nOK\r\n",
	})), false)
	if err != nil {
		t.Fatal("Expected: no error, got:", err)
	}
	rev, err := modem.Revision()
	if err != nil || rev != "11.617.00.00.11" {
		t.Errorf("Revision() = %q, %v, want 11.617.00.00.11", rev, err)
	}
	assertOOBCommands(t, modem, []Packet{RSSIStatus{16}})
}

func TestRestart(t *testing.T) {
	var port bytes.Buffer
	if err := Restart(&port); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if got := port.String(); got != "AT+CFUN=1,1\r\n" {
		t.Errorf("Restart wrote %q, want %q", got, "AT+CFUN=1,1\r\n")
	}
}

var storageAreasReplay = []string{
	"->AT+CPMS=?\r\n",
	"<-\r\n+CPMS: (\"ME\",\"MT\",\"SM\",\"SR\"),(\"ME\",\"MT\",\"SM\",\"SR\"),(\"ME\",\"MT\",\"SM\",\"SR\")\r\n\r\nOK\r\n",
}

func TestSupportedStorageAreas(t *testing.T) {
	modem, err := New(NewMockSerialPort(appendLists(initReplay, storageAreasReplay)), true)
	if err != nil {
		t.Error("Expected: no error, got:", err)
	}

	msg, _ := modem.SupportedStorageAreas()
	expected := StorageAreas{
		[]string{"ME", "MT", "SM", "SR"},
		[]string{"ME", "MT", "SM", "SR"},
		[]string{"ME", "MT", "SM", "SR"},
	}
	got, want := fmt.Sprint(*msg), fmt.Sprint(expected)
	if got != want {
		t.Errorf("Expected: %#v, got %#v", expected, msg)
	}
	modem.Close()
}
