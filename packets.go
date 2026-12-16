package gogsmmodem

import (
	"fmt"
	"time"
)

// Packet is an answer or a report that the modem sent. Its dynamic type is
// one of the types in this file.
type Packet any

// ServiceStatus is a +ZPASR report: the service the modem has.
type ServiceStatus struct {
	Status string
}

// NetworkStatus is a +ZDONR report: the network the modem is on.
type NetworkStatus struct {
	Network string
}

// SignalStatus is a ^HCSQ report: the system mode and its signal values.
type SignalStatus struct {
	Signal string
	RSSI int
	RSSP int
	SINR int
	RSRQ int
}

// RSSIStatus is a ^RSSI report: the received signal strength.
type RSSIStatus struct {
	RSSI int
}

// Registration states of 3GPP TS 27.007 for +CREG and +CEREG.
const (
	RegistrationNotSearching   = 0
	RegistrationHome           = 1
	RegistrationSearching      = 2
	RegistrationDenied         = 3
	RegistrationUnknown        = 4
	RegistrationRoaming        = 5
	RegistrationSMSOnlyHome    = 6
	RegistrationSMSOnlyRoaming = 7
)

// registrationStates names the registration states for String.
var registrationStates = map[int]string{
	RegistrationNotSearching:   "not searching",
	RegistrationHome:           "home network",
	RegistrationSearching:      "searching",
	RegistrationDenied:         "registration denied",
	RegistrationUnknown:        "unknown",
	RegistrationRoaming:        "roaming",
	RegistrationSMSOnlyHome:    "SMS only, home network",
	RegistrationSMSOnlyRoaming: "SMS only, roaming",
}

// Registration is a +CREG or +CEREG answer or report: the modem's
// registration with the network. Command is "+CREG" or "+CEREG". Area is
// the location or tracking area code and Cell the cell id, both in hex and
// empty when the modem does not report them. AcT is the access technology,
// and -1 when not reported.
type Registration struct {
	Command string
	State   int
	Area    string
	Cell    string
	AcT     int
}

// IsRegistered reports whether State is registered, on the home network or
// roaming, for every service or for SMS only.
func (r Registration) IsRegistered() bool {
	switch r.State {
	case RegistrationHome, RegistrationRoaming, RegistrationSMSOnlyHome, RegistrationSMSOnlyRoaming:
		return true
	}
	return false
}

// String returns the command and the state, such as "+CREG: 2 (searching)".
func (r Registration) String() string {
	s := fmt.Sprintf("%s: %d", r.Command, r.State)
	if name, ok := registrationStates[r.State]; ok {
		s += " (" + name + ")"
	}
	return s
}

// Operator is the +COPS answer: how the modem selects its network, and the
// network it is on. Format and AcT are -1, and Name is empty, while the
// modem is on no network.
type Operator struct {
	Mode   int
	Format int
	Name   string
	AcT    int
}

// SignalQuality is the +CSQ answer. RSSI runs from 0 (-113 dBm or less) to
// 31 (-51 dBm or more), and BER from 0 to 7. The value 99 is unknown in
// both.
type SignalQuality struct {
	RSSI int
	BER  int
}

// RFSwitch is a ^RFSWITCH answer or report of a Huawei modem: the state of
// the radio's software switch, which the modem stores, and of its hardware
// switch, the W_DISABLE# pin.
type RFSwitch struct {
	Software bool
	Hardware bool
}

// IsOn reports whether the radio is on, which it is only when both
// switches are on.
func (s RFSwitch) IsOn() bool {
	return s.Software && s.Hardware
}

// MessageNotification is a +CMTI report: a new message at Index in Storage.
type MessageNotification struct {
	Storage string
	Index   int
}

// SMSCAddress is the +CSCA answer: the service centre address.
type SMSCAddress struct {
	Args []any
}

// Message is a +CMGR or +CMGL answer: one stored message. Body holds the
// lines of the text joined with "\n". An empty line of the text is not kept.
type Message struct {
	Index     int
	Status    string
	Telephone string
	Timestamp time.Time
	Body      string
	Last      bool
}

// StorageAreas is the +CPMS=? answer: the storage areas the modem offers.
type StorageAreas struct {
	Received []string
	Sent     []string
	New      []string
}

// StorageInfo is the answer of +CPMS with areas: the used and the maximum
// space of each area.
type StorageInfo struct {
	UsedSpace1, MaxSpace1, UsedSpace2, MaxSpace2, UsedSpace3, MaxSpace3 int
}

// MessageList is the +CMGL answer: the stored messages.
type MessageList []Message

// Text is the answer of a command that answers with lines of text and no
// command name, such as +CGMR.
type Text struct {
	Lines []string
}

// OK is the answer of a command the modem accepted.
type OK struct{}

// Prompt is the "> " the modem sends when it waits for the body of a
// command such as +CMGS.
type Prompt struct{}

// ERROR is the answer of a command the modem refused.
type ERROR struct {
	// Status is the modem's final line: ERROR, +CME ERROR: <n> or
	// +CMS ERROR: <n>.
	Status string
}

// UnknownPacket is a line the package does not parse: its command and its
// arguments.
type UnknownPacket struct {
	Command string
	Args    []any
}
