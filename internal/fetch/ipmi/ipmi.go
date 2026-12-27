package ipmi

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The ipmi request type asks a server's BMC, over IPMI 2.0 on the LAN
// (RMCP+, UDP port 623), for its sensors, its chassis, its event log and its
// power draw: what ipmi_exporter reads, with nothing to install on the
// server and nothing but the standard library. Its target is the BMC, as
// host or host:port. A scrape opens a session as request.username, with the
// password of request.password_file, at request.privilege, under cipher
// suite 17 or 3, and asks:
//   - Get Device ID, always: the BMC's firmware and IPMI version, and who
//     made it;
//   - with chassis, Get Chassis Status: power, faults and intrusion;
//   - with sensors, the Sensor Data Record repository, which describes each
//     sensor, and Get Sensor Reading of each: its value in its unit and its
//     state. What was read of the repository is kept while it does not
//     change (ipmisdr.go);
//   - with sel, Get SEL Info: how many entries the event log holds, and how
//     much room is left, and with sel_entries its entries (ipmisel.go);
//   - with power, DCMI's Get Power Reading: the watts the server draws, null
//     on a BMC without DCMI.
//
//	request:
//	  type: ipmi
//	  username: monitor
//	  password_file: /etc/exporter/ipmi-password
//
// The answer is one JSON document of what each read found. A read the BMC
// refused, with a completion code, is among errors and leaves its part
// null; a BMC that stops answering, or a session that does not open, fails
// the scrape. The session is closed at the end of the scrape.
//
// IPMI 1.5 sessions, whose logins send the password or its MD5, are not
// spoken, nor are sensors behind another controller than the BMC, which
// would need bridging.

// IPMIConfig is an ipmi collector's own request keys.
type IPMIConfig struct {
	// CipherSuite is 17, the default, or 3.
	CipherSuite int `yaml:"cipher_suite"`
	// Privilege is the session's: user, the default, operator or
	// administrator.
	Privilege string `yaml:"privilege"`
	// KgFile holds the BMC key of a BMC that has one; without it, the
	// password stands for it.
	KgFile string `yaml:"kg_file"`
	// Reads is what a scrape asks for: sensors, chassis, sel and power, all
	// when left out, and sel_entries.
	Reports []string `yaml:"reports"`
}

// ipmiRequest is an ipmi collector's own keys.
func ipmiRequest(c *model.Collector) IPMIConfig {
	own, _ := c.Request.Own.(IPMIConfig)
	return own
}

const (
	ipmiMethod  = "RMCP+"
	ipmiTimeout = 30 * time.Second
	// A request not answered within ipmiResendInterval is sent again, at
	// most ipmiSends times in all, and Close Session is waited for
	// ipmiCloseTimeout.
	ipmiResendInterval = time.Second
	ipmiSends          = 3
	ipmiCloseTimeout   = time.Second
	ipmiDefaultSuite   = 17

	readSensors    = "sensors"
	readChassis    = "chassis"
	readSEL        = "sel"
	readSELEntries = "sel_entries"
	readPower      = "power"

	// The network functions and commands asked (IPMI 2.0 appendix G, DCMI
	// 1.5 § 6.6).
	netFnChassis               = 0x00
	netFnSensor                = 0x04
	netFnApp                   = 0x06
	netFnStorage               = 0x0a
	netFnGroup                 = 0x2c
	cmdGetChassisStatus        = 0x01
	cmdGetSensorReading        = 0x2d
	cmdGetDeviceID             = 0x01
	cmdSetSessionPrivilege     = 0x3b
	cmdCloseSession            = 0x3c
	cmdGetSDRRepositoryInfo    = 0x20
	cmdReserveSDRRepository    = 0x22
	cmdGetSDR                  = 0x23
	cmdGetSELInfo              = 0x40
	cmdDCMIGetPowerReading     = 0x02
	dcmiGroup                  = 0xdc
	ccInvalidCommand           = 0xc1
	ccReservationCanceled      = 0xc5
	ccCannotReturnBytes        = 0xca
	ccNotPresent               = 0xcb
	ccInvalidDataField         = 0xcc
	ccIllegalForSensor         = 0xcd
	ccNotInPresentState        = 0xd5
	ccSubFunctionDisabled      = 0xd6
	ipmiPrivilegeUser          = 2
	ipmiPrivilegeOperator      = 3
	ipmiPrivilegeAdministrator = 4
)

// ipmiReports are the values of request.reports, and ipmiPrivileges those of
// request.privilege with the level each asks for.
var (
	ipmiReports    = []string{readSensors, readChassis, readSEL, readPower, readSELEntries}
	ipmiDefaults   = []string{readSensors, readChassis, readSEL, readPower}
	ipmiPrivileges = map[string]byte{"user": ipmiPrivilegeUser, "operator": ipmiPrivilegeOperator, "administrator": ipmiPrivilegeAdministrator}
)

// ipmiCompletion names the completion codes (IPMI 2.0 § 5.2).
var ipmiCompletion = map[byte]string{
	0xc0: "node busy", 0xc1: "invalid command", 0xc2: "command invalid for the LUN", 0xc3: "timeout while processing",
	0xc4: "out of space", 0xc5: "reservation cancelled", 0xc6: "request data truncated", 0xc7: "request data length invalid",
	0xc8: "request data field length limit exceeded", 0xc9: "parameter out of range", 0xca: "cannot return the number of bytes requested",
	0xcb: "requested sensor, data or record not present", 0xcc: "invalid data field in the request",
	0xcd: "command illegal for the sensor or record type", 0xce: "command response could not be provided",
	0xcf: "duplicated request", 0xd0: "SDR repository in update mode", 0xd1: "device in firmware update mode",
	0xd2: "BMC initialization in progress", 0xd3: "destination unavailable", 0xd4: "insufficient privilege level",
	0xd5: "not supported in the present state", 0xd6: "sub-function disabled or unavailable", 0xff: "unspecified error",
}

func init() {
	fetch.RegisterRequestType(&fetch.RequestType{
		Name:         fetch.RequestTypeIPMI,
		Counters:     []fetch.TypeCounter{{Suffix: "sensor_read_errors_total", Help: "Sensors whose reading the BMC failed to give this collector, each in its document's errors."}, {Suffix: "session_failures_total", Help: "Sessions this collector could not open with the BMC, which failed their scrape."}},
		Fields:       []string{"username", "password_file", "allowed_targets", "denied_targets"},
		Config:       IPMIConfig{},
		KeyRules:     ipmiKeyRules,
		Overrides:    []string{"timeout", fetch.PathParamPrefix},
		TargetFields: []string{"timeout"},
		Requester:    ipmiRequester{},
		JSONAnswer:   true,
		TargetHint:   func(*model.Collector) (string, string) { return "BMC", "host or host:623" },
		AnswerHint:   "Paste the JSON document the exporter makes of the BMC's answers, as the Response of a run shows it",
		UnusedParams: fetch.UnusedParamsInLabels,
		Stage:        "ipmi",
		CheckFiles: func(c *model.Collector, t *model.StaticTarget) []string {
			if t != nil {
				return nil
			}
			if _, _, err := ipmiCredentials(c); err != nil {
				return []string{fmt.Sprintf("collector %q: %v; a scrape would fail on it now (the file is read at each scrape, so one put in place later is used then)", c.Name, err)}
			}
			return nil
		},
	})
}

// ipmiRequester is the ipmi request type's Requester.
type ipmiRequester struct {
	fetch.ParsedTarget[ipmiTarget]
}

// ipmiTarget reads an ipmi target: label returns the url label of a
// request of it.
type ipmiTarget struct{}

func (ipmiTarget) Label(target string) (string, error) {
	address, err := parseIPMITarget(target)
	if err != nil {
		return "", err
	}
	return "ipmi://" + address.HostPort, nil
}

// Validate checks an ipmi collector's request and fills in its defaults:
// the account, the cipher suite, the privilege and what is read.
func (ipmiRequester) Validate(c *model.Collector) error {
	r := ipmiRequest(c)
	if r.CipherSuite == 0 {
		r.CipherSuite = ipmiDefaultSuite
	}
	if r.Privilege == "" {
		r.Privilege = "user"
	}
	if r.Reports == nil {
		r.Reports = slices.Clone(ipmiDefaults)
	}
	switch {
	case c.Request.Username == "":
		return fmt.Errorf("collector %q has no request.username; an ipmi collector logs in to the BMC as a user of it, so name one", c.Name)
	case len(c.Request.Username) > ipmiMaxUsername || strings.ContainsFunc(c.Request.Username, func(r rune) bool { return r < 0x20 || r == 0x7f }):
		return fmt.Errorf("collector %q request.username is longer than %d bytes or has a control character; an IPMI user's name is at most %d bytes", c.Name, ipmiMaxUsername, ipmiMaxUsername)
	case strings.TrimSpace(c.Request.PasswordFile) == "" && !c.RequestNotMade:
		return fmt.Errorf("collector %q has no request.password_file; name the file that holds the password of %s", c.Name, c.Request.Username)
	case fetch.HasPathParams(c.Request.Username) || fetch.HasPathParams(c.Request.PasswordFile) || fetch.HasPathParams(r.KgFile):
		return fmt.Errorf("collector %q request.username, password_file or kg_file has a placeholder; the account and the key are used as they are written", c.Name)
	case ipmiSuites[r.CipherSuite].id == 0:
		return fmt.Errorf("collector %q request.cipher_suite is %d; want 17, RAKP-HMAC-SHA256 with HMAC-SHA256-128 and AES-CBC-128, or 3, the same over SHA-1", c.Name, r.CipherSuite)
	case ipmiPrivileges[r.Privilege] == 0:
		return fmt.Errorf("collector %q request.privilege is %q; want user, operator or administrator, in lower case", c.Name, r.Privilege)
	case len(r.Reports) == 0:
		return fmt.Errorf("collector %q request.reports is empty; list what a scrape asks for of sensors, chassis, sel, sel_entries and power, or leave it out for all but sel_entries", c.Name)
	}
	for i, read := range r.Reports {
		if !slices.Contains(ipmiReports, read) {
			return fmt.Errorf("collector %q request.reports has %q; want sensors, chassis, sel, sel_entries or power, in lower case", c.Name, read)
		}
		if slices.Contains(r.Reports[:i], read) {
			return fmt.Errorf("collector %q request.reports lists %s twice", c.Name, read)
		}
	}
	c.Request.Own = r
	return nil
}

// ipmiKeyRules is what the configuration schema says of an ipmi
// collector's own keys.
func ipmiKeyRules() map[string]map[string]any {
	return map[string]map[string]any{
		"cipher_suite": {"minimum": 0, "maximum": 17, "not": map[string]any{"enum": []int{1, 2}}, "description": "ipmi: the cipher suite the session is opened with: 17, the default, also when left out or 0, RAKP-HMAC-SHA256 with HMAC-SHA256-128 and AES-CBC-128, or 3, the same over SHA-1, for a BMC without 17. See docs/IPMI.md#the-session."},
		"privilege":    {"enum": fetch.SchemaOptionalEnum([]string{"user", "operator", "administrator"}), "description": "ipmi: the session's privilege level: user, the default, which every read needs at most, operator or administrator, for a BMC that asks more of its user."},
		"kg_file":      {"description": "ipmi: the file that holds the BMC key of a BMC set up with one (two-key login), read at each scrape, at most 20 bytes, written as they are or as 0x and hexadecimal digits. Left out, the password stands for it, as on a BMC without one."},
		"reports":      {"items": map[string]any{"enum": ipmiReports}, "minItems": 1, "uniqueItems": true, "description": "ipmi: what a scrape asks for: sensors, chassis, sel and power, all of them when left out, and sel_entries, the event log's entries, read since the last scrape (Get SEL Entry). Get Device ID is always asked."},
	}
}

// Fetch performs one request of an ipmi collector.
func (ipmiRequester) Fetch(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, _ http.Header) (*fetch.HTTPResponse, error) {
	return fetchIPMI(ctx, target, c, overrides)
}

// Method is the http_method label of an ipmi request: the protocol spoken.
func (ipmiRequester) Method(*model.Collector, fetch.RequestOverrides) string { return ipmiMethod }

// ipmiPorts gives a target without a port the BMC's, UDP 623.
var ipmiPorts = map[string]int{"": 623}

// parseIPMITarget reads a target: host, host:port or [v6]:port, port 623
// when it names none. Nothing else may come with it.
func parseIPMITarget(target string) (fetch.NetAddress, error) {
	return fetch.ParseNetTarget("ipmi", target, ipmiPorts, false)
}

// ipmiCredentials reads the password and the BMC key, if the collector
// names one. An empty file is a failure: a collector that names a file
// never means a login with no password.
func ipmiCredentials(c *model.Collector) (password, kg []byte, err error) {
	text, err := fetch.ReadCredentialFile(c.Request.PasswordFile)
	if err != nil {
		return nil, nil, fmt.Errorf("reading request.password_file: %w", err)
	}
	switch {
	case text == "":
		return nil, nil, fmt.Errorf("request.password_file %s is empty", c.Request.PasswordFile)
	case len(text) > ipmiMaxPassword:
		return nil, nil, fmt.Errorf("the password of request.password_file is %d bytes, and IPMI 2.0 takes at most %d", len(text), ipmiMaxPassword)
	}
	password = []byte(text)
	r := ipmiRequest(c)
	if r.KgFile == "" {
		return password, nil, nil
	}
	key, err := fetch.ReadCredentialFile(r.KgFile)
	if err != nil {
		return nil, nil, fmt.Errorf("reading request.kg_file: %w", err)
	}
	kg = []byte(key)
	if digits, ok := strings.CutPrefix(key, "0x"); ok {
		if kg, err = hex.DecodeString(digits); err != nil {
			return nil, nil, fmt.Errorf("request.kg_file %s starts with 0x and is not hexadecimal digits after it", r.KgFile)
		}
	}
	switch {
	case len(kg) == 0:
		return nil, nil, fmt.Errorf("request.kg_file %s is empty", r.KgFile)
	case len(kg) > ipmiMaxPassword:
		return nil, nil, fmt.Errorf("the BMC key of request.kg_file is %d bytes, and IPMI 2.0 takes at most %d", len(kg), ipmiMaxPassword)
	}
	return password, kg, nil
}

// ipmiDocument is what a scrape found, as the transforms read it.
type ipmiDocument struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// Address is the address the session was opened with, host:port.
	Address     string          `json:"address"`
	CipherSuite int             `json:"cipher_suite"`
	Privilege   string          `json:"privilege"`
	Device      *ipmiDeviceDoc  `json:"device"`
	Chassis     *ipmiChassisDoc `json:"chassis"`
	Sensors     []ipmiSensorDoc `json:"sensors"`
	// SDRFromCache says the sensors' records were those kept from an
	// earlier scrape, the repository unchanged.
	SDRFromCache    bool          `json:"sdr_from_cache"`
	SEL             *ipmiSELDoc   `json:"sel"`
	Power           *ipmiPowerDoc `json:"power"`
	Errors          []string      `json:"errors"`
	DurationSeconds float64       `json:"duration_seconds"`
}

// ipmiDeviceDoc is Get Device ID's answer.
type ipmiDeviceDoc struct {
	DeviceID         int    `json:"device_id"`
	DeviceRevision   int    `json:"device_revision"`
	FirmwareRevision string `json:"firmware_revision"`
	IPMIVersion      string `json:"ipmi_version"`
	ManufacturerID   int    `json:"manufacturer_id"`
	ProductID        int    `json:"product_id"`
}

// ipmiChassisDoc is Get Chassis Status's answer.
type ipmiChassisDoc struct {
	PowerOn            bool   `json:"power_on"`
	PowerOverload      bool   `json:"power_overload"`
	PowerInterlock     bool   `json:"power_interlock"`
	PowerFault         bool   `json:"power_fault"`
	PowerControlFault  bool   `json:"power_control_fault"`
	PowerRestorePolicy string `json:"power_restore_policy"`
	Intrusion          bool   `json:"intrusion"`
	FrontPanelLockout  bool   `json:"front_panel_lockout"`
	DriveFault         bool   `json:"drive_fault"`
	CoolingFault       bool   `json:"cooling_fault"`
}

// ipmiSensorDoc is a sensor and its reading.
type ipmiSensorDoc struct {
	Name        string `json:"name"`
	Number      int    `json:"number"`
	Type        string `json:"type"`
	TypeCode    int    `json:"type_code"`
	Entity      string `json:"entity"`
	ReadingType string `json:"reading_type"`
	// Available says the BMC gave a reading: it scans the sensor, and the
	// reading is not marked unavailable.
	Available bool     `json:"available"`
	Value     *float64 `json:"value"`
	Unit      string   `json:"unit"`
	// State is a threshold sensor's: nominal, warning past a non-critical
	// threshold, critical past a critical or non-recoverable one.
	State *string `json:"state"`
	// States is a discrete sensor's asserted states, a bit each.
	States *int   `json:"states"`
	Error  string `json:"error"`
}

// ipmiSELDoc is Get SEL Info's answer.
type ipmiSELDoc struct {
	Entries   int  `json:"entries"`
	FreeBytes int  `json:"free_bytes"`
	Overflow  bool `json:"overflow"`
	// The Unix seconds of the last addition and erase, by the BMC's clock;
	// null when it does not know.
	LastAddTimestamp   *int64 `json:"last_add_timestamp"`
	LastEraseTimestamp *int64 `json:"last_erase_timestamp"`
	// Events are the newest entries, the newest first, and
	// EventsBySensorType every entry's count by sensor type, with
	// sel_entries (ipmisel.go); null without it.
	Events             []ipmiSELEventDoc `json:"events"`
	EventsBySensorType []ipmiSELTypeDoc  `json:"events_by_sensor_type"`
}

// ipmiPowerDoc is DCMI's Get Power Reading's answer.
type ipmiPowerDoc struct {
	CurrentWatts  int     `json:"current_watts"`
	MinimumWatts  int     `json:"minimum_watts"`
	MaximumWatts  int     `json:"maximum_watts"`
	AverageWatts  int     `json:"average_watts"`
	PeriodSeconds float64 `json:"period_seconds"`
	Active        bool    `json:"active"`
}

// fetchIPMI opens a session with the BMC, asks it what the collector reads
// and answers what it found as JSON.
func fetchIPMI(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides) (*fetch.HTTPResponse, error) {
	start := time.Now()
	address, err := parseIPMITarget(target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := fetch.NetBudget(ctx, overrides, ipmiTimeout)
	defer cancel()
	// The host's name now; the address the datagrams go to when the socket
	// is connected.
	if ctx, err = fetch.NetGuard(ctx, c, "ipmi", address.HostPort); err != nil {
		return nil, err
	}
	password, kg, err := ipmiCredentials(c)
	if err != nil {
		return nil, err
	}
	r := ipmiRequest(c)
	at := fetch.TraceRequestAt(ctx, ipmiMethod, "ipmi://"+address.HostPort, http.Header{"Ipmi-Reports": {strings.Join(r.Reports, ",")}}, "", false)
	doc, err := ipmiScrape(ctx, address, c, ipmiLogin{
		username: c.Request.Username, password: password, kg: kg,
		privilege: ipmiPrivileges[r.Privilege], suite: ipmiSuites[r.CipherSuite],
	})
	if err != nil {
		at.Outcome("error: "+err.Error(), true)
		return nil, err
	}
	at.Outcome(fmt.Sprintf("%d sensors, %d errors", len(doc.Sensors), len(doc.Errors)), false)
	for i := range doc.Sensors {
		if doc.Sensors[i].Error != "" {
			fetch.CountType(ctx, "sensor_read_errors_total", "", 1)
		}
	}
	doc.DurationSeconds = time.Since(start).Seconds()
	return fetch.AnswerJSON(doc, target, c, start)
}

// ipmiScrape opens the session, makes each read and closes the session.
// A completion code other than success is the read's error, among the
// document's; a read that gets no answer fails the scrape.
func ipmiScrape(ctx context.Context, address fetch.NetAddress, c *model.Collector, login ipmiLogin) (*ipmiDocument, error) {
	conn, lookup, err := fetch.DialUDP(ctx, address.HostPort)
	fetch.TracePhases(ctx, lookup)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	// A scrape cancelled before its deadline, as when every probe waiting
	// for it went away, ends the read too; but not once the session is
	// being closed, which a scrape that ended at its deadline or was
	// cancelled does too: the hook runs on a goroutine of its own, which can
	// come after Close Session set the socket's deadline anew.
	var hook sync.Mutex
	closing := false
	stop := context.AfterFunc(ctx, func() {
		hook.Lock()
		defer hook.Unlock()
		if !closing {
			_ = conn.SetDeadline(time.Unix(1, 0))
		}
	})
	defer stop()

	session, err := openIPMISession(ctx, conn, address.HostPort, login)
	if err != nil {
		fetch.CountType(ctx, "session_failures_total", "", 1)
		return nil, err
	}
	defer func() {
		hook.Lock()
		closing = true
		hook.Unlock()
		session.close(ctx)
	}()
	r := ipmiRequest(c)
	_, port, _ := net.SplitHostPort(address.HostPort)
	doc := &ipmiDocument{Host: address.Host, Address: conn.RemoteAddr().String(), CipherSuite: login.suite.id, Privilege: r.Privilege, Errors: []string{}}
	doc.Port, _ = strconv.Atoi(port)
	// A session opens at user level; a higher one is asked for.
	if login.privilege > ipmiPrivilegeUser {
		answer, err := session.command(ctx, netFnApp, cmdSetSessionPrivilege, 0, []byte{login.privilege}, "Set Session Privilege Level")
		if err != nil {
			return nil, err
		}
		if answer.code != 0 {
			return nil, fmt.Errorf("%w; the user may not have request.privilege", session.failed("Set Session Privilege Level", answer, 0))
		}
	}
	// A read the BMC answered otherwise than as asked is the document's
	// error; one it did not answer, or the socket's failure, ends the scrape.
	note := func(err error) error {
		var socket ipmiSocketError
		if errors.Is(err, errIPMINoAnswer) || errors.As(err, &socket) || ctx.Err() != nil {
			return err
		}
		doc.Errors = append(doc.Errors, err.Error())
		return nil
	}
	reads := []struct {
		read string
		do   func() error
	}{
		{"", func() error { return session.device(ctx, doc) }},
		{readChassis, func() error { return session.chassis(ctx, doc) }},
		{readSensors, func() error { return session.sensors(ctx, doc, c.Name+"\x00"+address.HostPort) }},
		{readSEL, func() error { return session.sel(ctx, doc) }},
		{readSELEntries, func() error {
			return session.selEntries(ctx, doc, c.Name+"\x00"+address.HostPort, slices.Contains(r.Reports, readSEL))
		}},
		{readPower, func() error { return session.power(ctx, doc) }},
	}
	for _, read := range reads {
		if read.read != "" && !slices.Contains(r.Reports, read.read) {
			continue
		}
		if err := read.do(); err != nil {
			if err := note(err); err != nil {
				return nil, err
			}
		}
	}
	return doc, nil
}

// failed is the failure of a command the BMC answered with a completion
// code other than success, or with less data than least bytes.
func (s *ipmiSession) failed(what string, answer ipmiAnswer, least int) error {
	if answer.code == 0 {
		return fmt.Errorf("%s answered %s with %d bytes, fewer than the %d of its answer", s.address, what, len(answer.data), least)
	}
	said, ok := ipmiCompletion[answer.code]
	switch {
	case ok:
	case answer.code >= 0x80 && answer.code <= 0xbe:
		said = "a code of the command's own"
	default:
		said = "an OEM completion code"
	}
	return fmt.Errorf("%s answered %s with completion code %#02x, %s", s.address, what, answer.code, said)
}

// device asks Get Device ID.
func (s *ipmiSession) device(ctx context.Context, doc *ipmiDocument) error {
	answer, err := s.command(ctx, netFnApp, cmdGetDeviceID, 0, nil, "Get Device ID")
	if err != nil {
		return err
	}
	d := answer.data
	if answer.code != 0 || len(d) < 11 {
		return s.failed("Get Device ID", answer, 11)
	}
	// The minor revision and the IPMI version are BCD; the IPMI version's
	// major digit is its low nibble.
	doc.Device = &ipmiDeviceDoc{
		DeviceID: int(d[0]), DeviceRevision: int(d[1] & 0x0f),
		FirmwareRevision: fmt.Sprintf("%d.%02x", d[2]&0x7f, d[3]),
		IPMIVersion:      fmt.Sprintf("%d.%d", d[4]&0x0f, d[4]>>4),
		ManufacturerID:   int(d[6]) | int(d[7])<<8 | int(d[8]&0x0f)<<16,
		ProductID:        int(binary.LittleEndian.Uint16(d[9:])),
	}
	return nil
}

// chassis asks Get Chassis Status.
func (s *ipmiSession) chassis(ctx context.Context, doc *ipmiDocument) error {
	answer, err := s.command(ctx, netFnChassis, cmdGetChassisStatus, 0, nil, "Get Chassis Status")
	if err != nil {
		return err
	}
	d := answer.data
	if answer.code != 0 || len(d) < 3 {
		return s.failed("Get Chassis Status", answer, 3)
	}
	doc.Chassis = &ipmiChassisDoc{
		PowerOn: d[0]&0x01 != 0, PowerOverload: d[0]&0x02 != 0, PowerInterlock: d[0]&0x04 != 0,
		PowerFault: d[0]&0x08 != 0, PowerControlFault: d[0]&0x10 != 0,
		PowerRestorePolicy: [...]string{"always_off", "previous", "always_on", "unknown"}[d[0]>>5&3],
		Intrusion:          d[2]&0x01 != 0, FrontPanelLockout: d[2]&0x02 != 0, DriveFault: d[2]&0x04 != 0, CoolingFault: d[2]&0x08 != 0,
	}
	return nil
}

// sensors reads the sensors' records, kept by key, and asks each sensor of
// the BMC for its reading. A sensor of another controller is listed
// unavailable, with why.
func (s *ipmiSession) sensors(ctx context.Context, doc *ipmiDocument, key string) error {
	records, cached, err := s.sensorRecords(ctx, key)
	if err != nil {
		return err
	}
	doc.SDRFromCache = cached
	doc.Sensors = make([]ipmiSensorDoc, 0, len(records))
	s.sensorNames = map[[2]byte]string{}
	for _, sdr := range records {
		if sdr.owner == ipmiBMCAddress {
			s.sensorNames[[2]byte{sdr.number, sdr.lun}] = sdr.name
		}
		sensor := ipmiSensorDoc{
			Name: sdr.name, Number: int(sdr.number), Type: ipmiSensorType(sdr.sensorType), TypeCode: int(sdr.sensorType),
			Entity: fmt.Sprintf("%d.%d", sdr.entityID, sdr.entityInstance), ReadingType: ipmiReadingType(sdr.readingType), Unit: sdr.unit,
		}
		if sdr.owner != ipmiBMCAddress {
			sensor.Error = fmt.Sprintf("the sensor is controller %#02x's, not the BMC's, and is read by bridging, which the ipmi type does not do", sdr.owner)
			doc.Sensors = append(doc.Sensors, sensor)
			continue
		}
		answer, err := s.command(ctx, netFnSensor, cmdGetSensorReading, sdr.lun, []byte{sdr.number}, fmt.Sprintf("Get Sensor Reading of %q", sdr.name))
		if err != nil {
			return err
		}
		s.reading(&sensor, sdr, answer)
		doc.Sensors = append(doc.Sensors, sensor)
	}
	return nil
}

// reading fills sensor in from Get Sensor Reading's answer (§ 35.14): the
// reading, whether the sensor is scanned and has one, and the thresholds
// it is past or the states asserted.
func (s *ipmiSession) reading(sensor *ipmiSensorDoc, sdr ipmiSDR, answer ipmiAnswer) {
	d := answer.data
	switch {
	case answer.code == ccNotPresent || answer.code == ccIllegalForSensor || answer.code == ccNotInPresentState:
		return // a sensor with no reading now, such as an empty slot's
	case answer.code != 0 || len(d) < 2:
		sensor.Error = s.failed("Get Sensor Reading", answer, 2).Error()
		return
	case d[1]&0x40 == 0 || d[1]&0x20 != 0:
		return // not scanned, or its reading unavailable
	}
	sensor.Available = true
	if sdr.readingType == 0x01 {
		if v, ok := sdr.value(d[0]); ok {
			sensor.Value = &v
		}
		state := "nominal"
		if len(d) >= 3 {
			switch {
			case d[2]&0x36 != 0: // lower critical or non-recoverable, upper critical or non-recoverable
				state = "critical"
			case d[2]&0x09 != 0: // lower or upper non-critical
				state = "warning"
			}
		}
		sensor.State = &state
		return
	}
	states := 0
	if len(d) >= 3 {
		states = int(d[2])
	}
	if len(d) >= 4 {
		states |= int(d[3]&0x7f) << 8
	}
	sensor.States = &states
}

// sel asks Get SEL Info.
func (s *ipmiSession) sel(ctx context.Context, doc *ipmiDocument) error {
	answer, err := s.command(ctx, netFnStorage, cmdGetSELInfo, 0, nil, "Get SEL Info")
	if err != nil {
		return err
	}
	d := answer.data
	if answer.code != 0 || len(d) < 14 {
		return s.failed("Get SEL Info", answer, 14)
	}
	timestamp := func(b []byte) *int64 {
		// 0, as 0xffffffff, is a time the BMC does not know: OpenIPMI's
		// answers it of a log never added to, or never erased.
		if t := binary.LittleEndian.Uint32(b); t != sdrUnknownTime && t != 0 {
			seconds := int64(t)
			return &seconds
		}
		return nil
	}
	doc.SEL = &ipmiSELDoc{
		Entries: int(binary.LittleEndian.Uint16(d[1:])), FreeBytes: int(binary.LittleEndian.Uint16(d[3:])),
		LastAddTimestamp: timestamp(d[5:]), LastEraseTimestamp: timestamp(d[9:]), Overflow: d[13]&0x80 != 0,
	}
	return nil
}

// power asks DCMI's Get Power Reading for the system's power statistics. A
// BMC without DCMI, or with its power management off, answers that it does
// not know the command, which leaves power null and is no error.
func (s *ipmiSession) power(ctx context.Context, doc *ipmiDocument) error {
	answer, err := s.command(ctx, netFnGroup, cmdDCMIGetPowerReading, 0, []byte{dcmiGroup, 0x01, 0, 0}, "DCMI Get Power Reading")
	if err != nil {
		return err
	}
	switch answer.code {
	case ccInvalidCommand, ccInvalidDataField, ccSubFunctionDisabled, ccNotInPresentState:
		return nil
	}
	d := answer.data
	if answer.code != 0 || len(d) < 18 || d[0] != dcmiGroup {
		return s.failed("DCMI Get Power Reading", answer, 18)
	}
	doc.Power = &ipmiPowerDoc{
		CurrentWatts: int(binary.LittleEndian.Uint16(d[1:])), MinimumWatts: int(binary.LittleEndian.Uint16(d[3:])),
		MaximumWatts: int(binary.LittleEndian.Uint16(d[5:])), AverageWatts: int(binary.LittleEndian.Uint16(d[7:])),
		PeriodSeconds: float64(binary.LittleEndian.Uint32(d[13:])) / 1000, Active: d[17]&0x40 != 0,
	}
	return nil
}
