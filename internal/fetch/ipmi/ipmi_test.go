package ipmi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/ipmitest"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// ipmiCollector is an ipmi collector of the stand-in's user monitor,
// edited by edit, validated.
func ipmiCollector(t *testing.T, password string, edit func(*model.Collector, *IPMIConfig)) *model.Collector {
	t.Helper()
	c, own := &model.Collector{Name: "ipmi", Request: model.RequestConfig{Type: fetch.RequestTypeIPMI, Username: "monitor"}}, IPMIConfig{}
	c.Request.PasswordFile = testutil.WriteFile(t, "password", password+"\n")
	if edit != nil {
		edit(c, &own)
	}
	c.Request.Own = own
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

// ipmiDoc scrapes target with c and reads the answer's document.
func ipmiDoc(t *testing.T, c *model.Collector, target string, timeout time.Duration) (ipmiDocument, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := fetch.FetchCollector(ctx, target, c, fetch.RequestOverrides{Timeout: timeout}, nil)
	if err != nil {
		return ipmiDocument{}, err
	}
	var doc ipmiDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v in %s", err, resp.Body)
	}
	return doc, nil
}

// serverBMC is a stand-in BMC with the sensors of a server: temperatures,
// a fan and a voltage, threshold sensors in each of their formats and
// states; a power supply's and two DIMMs' discrete states, the DIMMs sharing
// a compact record; a sensor of another controller; and DCMI's power
// reading.
func serverBMC(t *testing.T) *ipmitest.BMC {
	t.Helper()
	bmc := ipmitest.Start(t)
	bmc.AddRecords(
		ipmitest.FullRecord(ipmitest.Sensor{ID: 1, Number: 1, EntityID: 3, Instance: 1, Type: 0x01, Reading: 0x01, Unit: 1, M: 1, Name: "CPU Temp"}),
		ipmitest.FullRecord(ipmitest.Sensor{ID: 2, Number: 2, EntityID: 29, Instance: 1, Type: 0x04, Reading: 0x01, Unit: 18, M: 75, Name: "Fan1"}),
		ipmitest.FullRecord(ipmitest.Sensor{ID: 3, Number: 3, EntityID: 7, Instance: 1, Type: 0x02, Reading: 0x01, Unit: 4, M: 6, K2: -2, Name: "12V"}),
		ipmitest.FullRecord(ipmitest.Sensor{ID: 4, Number: 4, EntityID: 10, Instance: 1, Type: 0x08, Reading: 0x6f, Name: "PSU Status"}),
		ipmitest.CompactRecord(ipmitest.Sensor{ID: 5, Number: 0x10, EntityID: 32, Instance: 1, Type: 0x0c, Reading: 0x6f, Name: "DIMM"}, 2, 1),
		ipmitest.FullRecord(ipmitest.Sensor{ID: 6, Owner: 0x2c, Number: 5, Type: 0x01, Reading: 0x01, Unit: 1, M: 1, Name: "Remote"}),
		ipmitest.FullRecord(ipmitest.Sensor{ID: 7, Number: 6, Type: 0x01, Reading: 0x01, Unit: 1, M: 1, Name: "Inlet Temp"}),
		ipmitest.FullRecord(ipmitest.Sensor{ID: 8, Number: 7, Type: 0x01, Reading: 0x01, Units1: 0x80, Unit: 1, M: 1, Name: "Ambient"}),
	)
	power := []byte{0xdc}
	for _, watts := range []uint16{200, 100, 300, 180} {
		power = binary.LittleEndian.AppendUint16(power, watts)
	}
	power = binary.LittleEndian.AppendUint32(power, 1_700_000_000)
	power = binary.LittleEndian.AppendUint32(power, 1500)
	bmc.Edit(func(b *ipmitest.BMC) {
		b.Readings = map[byte][]byte{
			1:    {45, 0xc0, 0x00},      // 45 degrees, nominal
			2:    {80, 0xc0, 0x00},      // 6000 RPM
			3:    {200, 0xc0, 0x08},     // 12 V, past the upper non-critical threshold
			4:    {0, 0xc0, 0x01, 0x00}, // presence detected
			0x10: {0, 0xc0, 0x40, 0x01}, // states 6 and 8
			6:    {0, 0xe0, 0x00},       // scanned, reading unavailable
			7:    {0xf6, 0xc0, 0x02},    // -10 degrees, past the lower critical threshold
		}
		b.Power = append(power, 0x40)
	})
	return bmc
}

// A scrape opens a session with the BMC, under either cipher suite, and
// reads its device, its chassis, every sensor its SDR repository describes
// with its reading, its event log and its power draw:
//   - a threshold sensor's raw reading converts as its record says, in its
//     format, unsigned or two's complement, with its M and its exponent, and
//     its state is nominal, warning or critical by the thresholds it is
//     past;
//   - a discrete sensor gives the states asserted, the 15 bits of both
//     bytes;
//   - a compact record shared by two sensors gives each, its number and
//     its name's suffix counted on;
//   - a sensor without a reading now, or whose reading is unavailable, is
//     unavailable, and one of another controller says why it is not read;
//   - and the session is closed when the scrape ends.
func TestAnIPMIScrapeReadsTheBMC(t *testing.T) {
	for _, suite := range []int{17, 3} {
		bmc := serverBMC(t)
		c := ipmiCollector(t, "secret", func(_ *model.Collector, own *IPMIConfig) { own.CipherSuite = suite })
		doc, err := ipmiDoc(t, c, bmc.Addr, 0)
		if err != nil {
			t.Fatalf("suite %d: %v", suite, err)
		}
		if doc.CipherSuite != suite || doc.Privilege != "user" || len(doc.Errors) != 0 {
			t.Errorf("suite %d: %+v", suite, doc)
		}
		if d := doc.Device; d == nil || *d != (ipmiDeviceDoc{DeviceID: 32, DeviceRevision: 1, FirmwareRevision: "3.45", IPMIVersion: "2.0", ManufacturerID: 674, ProductID: 256}) {
			t.Errorf("suite %d: device %+v", suite, d)
		}
		if ch := doc.Chassis; ch == nil || !ch.PowerOn || ch.PowerRestorePolicy != "previous" || ch.Intrusion || ch.CoolingFault {
			t.Errorf("suite %d: chassis %+v", suite, ch)
		}
		got := []string{}
		for _, s := range doc.Sensors {
			line := s.Name + " " + s.Type + " " + s.Entity + " " + s.ReadingType
			if s.Value != nil {
				line += " " + formatFloat(*s.Value) + " " + s.Unit
			}
			if s.State != nil {
				line += " " + *s.State
			}
			if s.States != nil {
				line += " states=" + formatFloat(float64(*s.States))
			}
			if !s.Available {
				line += " unavailable"
			}
			if s.Error != "" {
				line += " (" + s.Error + ")"
			}
			got = append(got, line)
		}
		want := []string{
			"CPU Temp temperature 3.1 threshold 45 degrees C nominal",
			"Fan1 fan 29.1 threshold 6000 RPM nominal",
			"12V voltage 7.1 threshold 12 Volts warning",
			"PSU Status power_supply 10.1 sensor_specific states=1",
			"DIMM1 memory 32.1 sensor_specific states=320",
			"DIMM2 memory 32.2 sensor_specific unavailable",
			"Remote temperature 0.0 threshold unavailable (the sensor is controller 0x2c's, not the BMC's, and is read by bridging, which the ipmi type does not do)",
			"Inlet Temp temperature 0.0 threshold unavailable",
			"Ambient temperature 0.0 threshold -10 degrees C critical",
		}
		if !slices.Equal(got, want) {
			t.Errorf("suite %d: sensors\n%s\nwant\n%s", suite, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		if s := doc.SEL; s == nil || s.Entries != 12 || s.FreeBytes != 4096 || s.Overflow || s.LastAddTimestamp == nil || *s.LastAddTimestamp != 0x60101000 || s.LastEraseTimestamp != nil {
			t.Errorf("suite %d: sel %+v", suite, s)
		}
		if p := doc.Power; p == nil || *p != (ipmiPowerDoc{CurrentWatts: 200, MinimumWatts: 100, MaximumWatts: 300, AverageWatts: 180, PeriodSeconds: 1.5, Active: true}) {
			t.Errorf("suite %d: power %+v", suite, p)
		}
		if open := bmc.Sessions(); open != 0 {
			t.Errorf("suite %d: %d sessions left open", suite, open)
		}
	}
}

func formatFloat(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A session the BMC refuses fails the scrape saying why and what to do: a
// password that is not the user's, a user the BMC does not have, a cipher
// suite it does not offer, a privilege the user may not have, and a BMC key
// that is not the BMC's; with the BMC's key, the session opens.
func TestAnIPMISessionIsRefusedAsTheBMCSays(t *testing.T) {
	bmc := serverBMC(t)
	for _, c := range []struct {
		name     string
		password string
		edit     func(*model.Collector, *IPMIConfig)
		bmc      func(*ipmitest.BMC)
		want     string
	}{
		{"a wrong password", "wrong", nil, nil, "answered RAKP 1 with a code the password of request.password_file does not make"},
		{"an unknown user", "secret", func(c *model.Collector, _ *IPMIConfig) { c.Request.Username = "nobody" }, nil, "refused RAKP 1: unauthorized name: the BMC has no user of request.username"},
		{"a suite not offered", "secret", nil, func(b *ipmitest.BMC) { b.Suites = []int{3} }, "refused Open Session: no cipher suite match with the proposed security algorithms: the BMC does not offer cipher suite 17; set request.cipher_suite to the other of 3 and 17"},
		{"a privilege too high", "secret", func(_ *model.Collector, own *IPMIConfig) { own.Privilege = "administrator" }, func(b *ipmitest.BMC) { b.MaxPrivilege = 2 }, "refused RAKP 1: invalid role: the user may not have request.privilege; ask for a lower one"},
		{"a wrong BMC key", "secret", func(_ *model.Collector, own *IPMIConfig) {
			own.KgFile = testutil.WriteFile(t, "kg", "0x0102")
		}, func(b *ipmitest.BMC) { b.Kg = []byte{1, 2, 3} }, "answered RAKP 3 with an integrity check value the session's key does not make: the BMC key of request.kg_file is not the BMC's"},
	} {
		bmc.Edit(func(b *ipmitest.BMC) { b.Suites, b.MaxPrivilege, b.Kg = nil, 0, nil })
		if c.bmc != nil {
			bmc.Edit(c.bmc)
		}
		_, err := ipmiDoc(t, ipmiCollector(t, c.password, c.edit), bmc.Addr, 0)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	bmc.Edit(func(b *ipmitest.BMC) { b.Kg = []byte{1, 2, 3} })
	for _, key := range []string{"0x010203", "\x01\x02\x03"} {
		c := ipmiCollector(t, "secret", func(_ *model.Collector, own *IPMIConfig) { own.KgFile = testutil.WriteFile(t, "kg", key) })
		if _, err := ipmiDoc(t, c, bmc.Addr, 0); err != nil {
			t.Errorf("with the BMC's key %q: %v", key, err)
		}
	}
}

// A refusal that ends after its status, without the console's session ID, says
// why as a whole one does, at each step of the login.
func TestAnIPMIRefusalWithoutASessionIDSaysWhy(t *testing.T) {
	for _, c := range []struct {
		name string
		user string
		bmc  func(*ipmitest.BMC)
		want string
	}{
		{"Open Session", "", func(b *ipmitest.BMC) { b.Suites = []int{3} }, "refused Open Session: no cipher suite match with the proposed security algorithms: the BMC does not offer cipher suite 17; set request.cipher_suite to the other of 3 and 17"},
		{"RAKP 1", "nobody", nil, "refused RAKP 1: unauthorized name: the BMC has no user of request.username"},
		{"RAKP 3", "", func(b *ipmitest.BMC) { b.RefuseRAKP3 = 0x01 }, "refused RAKP 3: "},
	} {
		for _, short := range []bool{true, false} {
			bmc := serverBMC(t)
			bmc.Edit(func(b *ipmitest.BMC) { b.ShortRefusals = short })
			if c.bmc != nil {
				bmc.Edit(c.bmc)
			}
			collector := ipmiCollector(t, "secret", func(m *model.Collector, _ *IPMIConfig) {
				if c.user != "" {
					m.Request.Username = c.user
				}
			})
			_, err := ipmiDoc(t, collector, bmc.Addr, 0)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s, short %t: %v, want %q", c.name, short, err, c.want)
			}
		}
	}
}

// What was read of the SDR repository is kept while its record count and
// its last addition and erase stay the same: a second scrape reads only the
// readings, and one after a record was added reads the repository again. A
// BMC that does not date its repository's changes has it read at every
// scrape.
func TestTheSensorRecordsAreKeptWhileTheRepositoryIsUnchanged(t *testing.T) {
	bmc := serverBMC(t)
	bmc.Edit(func(b *ipmitest.BMC) { b.SDRAdded, b.SDRErased = 1_700_000_000, 0xffffffff })
	c := ipmiCollector(t, "secret", nil)
	walks := func() int {
		n := 0
		for _, a := range bmc.Asked() {
			if a.NetFn == ipmitest.NetFnStorage && a.Cmd == ipmitest.CmdReserveSDRRepository {
				n++
			}
		}
		return n
	}
	scrape := func() ipmiDocument {
		t.Helper()
		doc, err := ipmiDoc(t, c, bmc.Addr, 0)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	if doc := scrape(); doc.SDRFromCache || walks() != 1 || len(doc.Sensors) != 9 {
		t.Errorf("the first scrape: from cache %v, %d walks, %d sensors", doc.SDRFromCache, walks(), len(doc.Sensors))
	}
	if doc := scrape(); !doc.SDRFromCache || walks() != 1 || len(doc.Sensors) != 9 {
		t.Errorf("the second scrape: from cache %v, %d walks, %d sensors", doc.SDRFromCache, walks(), len(doc.Sensors))
	}
	bmc.AddRecords(ipmitest.FullRecord(ipmitest.Sensor{ID: 9, Number: 8, Type: 0x01, Reading: 0x01, Unit: 1, M: 1, Name: "New"}))
	bmc.Edit(func(b *ipmitest.BMC) { b.SDRAdded++ })
	if doc := scrape(); doc.SDRFromCache || walks() != 2 || len(doc.Sensors) != 10 {
		t.Errorf("after a record was added: from cache %v, %d walks, %d sensors", doc.SDRFromCache, walks(), len(doc.Sensors))
	}
	bmc.Edit(func(b *ipmitest.BMC) { b.SDRAdded, b.SDRErased = 0, 0xffffffff })
	scrape()
	if doc := scrape(); doc.SDRFromCache || walks() != 4 {
		t.Errorf("undated: from cache %v, %d walks", doc.SDRFromCache, walks())
	}
}

// A BMC that cannot answer a whole record has it read 16 bytes at a time,
// and a reservation a change of the repository cancelled is taken again
// and the record read anew: the sensors are those of a whole read.
func TestTheSDRRepositoryIsReadInPartsAndAfterACancelledReservation(t *testing.T) {
	bmc := serverBMC(t)
	bmc.Edit(func(b *ipmitest.BMC) { b.PartialSDR, b.CancelReservation = true, 4 })
	doc, err := ipmiDoc(t, ipmiCollector(t, "secret", nil), bmc.Addr, 0)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, s := range doc.Sensors {
		names = append(names, s.Name)
	}
	if want := []string{"CPU Temp", "Fan1", "12V", "PSU Status", "DIMM1", "DIMM2", "Remote", "Inlet Temp", "Ambient"}; !slices.Equal(names, want) || len(doc.Errors) != 0 {
		t.Errorf("sensors %v, errors %q", names, doc.Errors)
	}
}

// A record whose body the BMC refuses is an error of the document, and the
// sensors of the others are read; a scrape that reads none says it again.
func TestARefusedSensorRecordLeavesTheOthers(t *testing.T) {
	bmc := serverBMC(t)
	bmc.Edit(func(b *ipmitest.BMC) {
		b.SDRAdded = 1_700_000_000
		b.RefuseSDR = map[uint16]byte{2: 0xcb}
	})
	c := ipmiCollector(t, "secret", nil)
	for _, cached := range []bool{false, true} {
		doc, err := ipmiDoc(t, c, bmc.Addr, 0)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, s := range doc.Sensors {
			names = append(names, s.Name)
		}
		if want := []string{"CPU Temp", "12V", "PSU Status", "DIMM1", "DIMM2", "Remote", "Inlet Temp", "Ambient"}; doc.SDRFromCache != cached || !slices.Equal(names, want) {
			t.Errorf("from cache %v, sensors %q", doc.SDRFromCache, names)
		}
		if len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0], "answered Get SDR of record 2 with completion code 0xcb") {
			t.Errorf("errors %q", doc.Errors)
		}
	}
	// A busy BMC may give the record the next time, though its repository is
	// the same: nothing is kept of a read it cut short.
	bmc.Edit(func(b *ipmitest.BMC) { b.SDRAdded++; b.RefuseSDR = map[uint16]byte{2: 0xc0} })
	if doc, err := ipmiDoc(t, c, bmc.Addr, 0); err != nil || len(doc.Sensors) != 8 || len(doc.Errors) != 1 {
		t.Errorf("a busy BMC: %+v, %v", doc, err)
	}
	bmc.Edit(func(b *ipmitest.BMC) { b.RefuseSDR = nil })
	if doc, err := ipmiDoc(t, c, bmc.Addr, 0); err != nil || doc.SDRFromCache || len(doc.Sensors) != 9 || len(doc.Errors) != 0 {
		t.Errorf("no longer busy: %+v, %v", doc, err)
	}
}

// Only the first refused records are named, and the rest counted.
func TestRefusedSensorRecordsAreNamedUpToABound(t *testing.T) {
	var records ipmiSDRs
	for range sdrRefusalsNamed + 3 {
		records.refuse(0xcb, errors.New("refused"))
	}
	if said := records.errors(); len(said) != sdrRefusalsNamed+1 || said[sdrRefusalsNamed] != "and 3 more sensor data records were refused" || records.passing {
		t.Errorf("errors %q, passing %v", said, records.passing)
	}
}

// A read the BMC answers with a completion code other than success is an
// error of the document, its part null, and the other reads are made; a
// BMC without DCMI leaves power null and is no error, and one without
// sensors lists none. Only what
// request.reports lists is asked, beside Get Device ID, and a privilege above
// user is asked for after the session opens.
func TestTheReadsOfAnIPMIScrape(t *testing.T) {
	bmc := serverBMC(t)
	bmc.Edit(func(b *ipmitest.BMC) {
		b.Codes = map[[2]byte]byte{{ipmitest.NetFnChassis, ipmitest.CmdGetChassisStatus}: 0xd4}
		b.Power = nil
	})
	doc, err := ipmiDoc(t, ipmiCollector(t, "secret", nil), bmc.Addr, 0)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Chassis != nil || doc.Power != nil || doc.SEL == nil || len(doc.Sensors) != 9 || !slices.Equal(doc.Errors, []string{bmc.Addr + " answered Get Chassis Status with completion code 0xd4, insufficient privilege level"}) {
		t.Errorf("chassis %+v, power %+v, errors %q", doc.Chassis, doc.Power, doc.Errors)
	}

	before := len(bmc.Asked())
	c := ipmiCollector(t, "secret", func(_ *model.Collector, own *IPMIConfig) {
		own.Reports, own.Privilege = []string{readSEL}, "operator"
	})
	if _, err := ipmiDoc(t, c, bmc.Addr, 0); err != nil {
		t.Fatal(err)
	}
	asked := []ipmitest.Asked{}
	for _, a := range bmc.Asked()[before:] {
		asked = append(asked, ipmitest.Asked{NetFn: a.NetFn, Cmd: a.Cmd})
	}
	want := []ipmitest.Asked{
		{NetFn: ipmitest.NetFnApp, Cmd: ipmitest.CmdSetSessionPrivilege},
		{NetFn: ipmitest.NetFnApp, Cmd: ipmitest.CmdGetDeviceID},
		{NetFn: ipmitest.NetFnStorage, Cmd: ipmitest.CmdGetSELInfo},
		{NetFn: ipmitest.NetFnApp, Cmd: ipmitest.CmdCloseSession},
	}
	if !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
	bmc.Edit(func(b *ipmitest.BMC) { b.MaxPrivilege = 2 })
	if _, err := ipmiDoc(t, c, bmc.Addr, 0); err == nil || !strings.Contains(err.Error(), "refused RAKP 1: invalid role") {
		t.Errorf("operator of a user-only BMC: %v", err)
	}
	// A BMC whose repository has no record lists no sensor, and fails
	// nothing.
	if doc, err := ipmiDoc(t, ipmiCollector(t, "secret", nil), ipmitest.Start(t).Addr, 0); err != nil || doc.Sensors == nil || len(doc.Sensors) != 0 || len(doc.Errors) != 0 {
		t.Errorf("an empty repository: %+v, %v", doc, err)
	}
}

// A datagram that is lost is sent again, a second after, and the scrape
// goes on; so is a request whose answer was lost, under the next session
// sequence number, since the BMC drops one it has seen. A BMC that answers
// nothing fails the scrape at its deadline, saying what was not answered
// and how many times it was sent, and the session is closed even then.
func TestAnUnansweredIPMIRequestIsSentAgain(t *testing.T) {
	bmc := serverBMC(t)
	bmc.Edit(func(b *ipmitest.BMC) { b.Drop = 1 })
	chassis := ipmiCollector(t, "secret", func(_ *model.Collector, own *IPMIConfig) { own.Reports = []string{readChassis} })
	if _, err := ipmiDoc(t, chassis, bmc.Addr, 0); err != nil {
		t.Fatal(err)
	}
	bmc.Edit(func(b *ipmitest.BMC) { b.LoseAnswers = 1 })
	if doc, err := ipmiDoc(t, chassis, bmc.Addr, 0); err != nil || doc.Device == nil || doc.Chassis == nil {
		t.Fatalf("a lost answer: %+v, %v", doc, err)
	}
	// A BMC whose host answers that nothing listens any more fails the
	// scrape at once, not each read after it.
	closing := serverBMC(t)
	closing.Edit(func(b *ipmitest.BMC) { b.CloseAfter = &[2]byte{ipmitest.NetFnApp, ipmitest.CmdGetDeviceID} })
	if doc, err := ipmiDoc(t, ipmiCollector(t, "secret", nil), closing.Addr, 0); err == nil || !strings.Contains(err.Error(), "reading the answer to Get Chassis Status from "+closing.Addr+": ") {
		t.Errorf("a closed port: %+v, %v", doc, err)
	}
	// A scrape that ends at its deadline still closes its session, which
	// the BMC would otherwise keep until it timed out.
	hanging := serverBMC(t)
	hanging.Edit(func(b *ipmitest.BMC) {
		b.Ignore = map[[2]byte]bool{{ipmitest.NetFnChassis, ipmitest.CmdGetChassisStatus}: true}
	})
	if _, err := ipmiDoc(t, chassis, hanging.Addr, 1500*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a command never answered: %v", err)
	}
	if n := hanging.Sessions(); n != 0 {
		t.Errorf("%d sessions left open after the deadline", n)
	}
	// So does one cancelled while it waits, as when every probe waiting for
	// it went away.
	cancelled := serverBMC(t)
	cancelled.Edit(func(b *ipmitest.BMC) { b.Ignore = hanging.Ignore })
	ctx, cancel := context.WithCancel(context.Background())
	failed := make(chan error, 1)
	go func() {
		_, err := fetch.FetchCollector(ctx, cancelled.Addr, chassis, fetch.RequestOverrides{}, nil)
		failed <- err
	}()
	for !slices.Contains(cancelled.Asked(), ipmitest.Asked{NetFn: ipmitest.NetFnChassis, Cmd: ipmitest.CmdGetChassisStatus}) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-failed; !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled scrape: %v", err)
	}
	if n := cancelled.Sessions(); n != 0 {
		t.Errorf("%d sessions left open after the scrape was cancelled", n)
	}
	bmc.Edit(func(b *ipmitest.BMC) { b.Drop = 1000 })
	_, err := ipmiDoc(t, ipmiCollector(t, "secret", nil), bmc.Addr, 1500*time.Millisecond)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no answer to Open Session from "+bmc.Addr+" before the deadline, sent 2 times") {
		t.Errorf("%v", err)
	}
}

// An ipmi collector names its user and the file of the password, and its
// own keys are refused when they are not one of their values; a target is
// host or host:port, port 623.
func TestAnIPMICollectorIsValidated(t *testing.T) {
	for _, c := range []struct {
		edit func(*model.Collector, *IPMIConfig)
		want string
	}{
		{func(c *model.Collector, _ *IPMIConfig) { c.Request.Username = "" }, "has no request.username"},
		{func(c *model.Collector, _ *IPMIConfig) { c.Request.Username = "a-user-name-of-17" }, "request.username is longer than 16 bytes"},
		{func(c *model.Collector, _ *IPMIConfig) { c.Request.PasswordFile = "" }, "has no request.password_file"},
		{func(_ *model.Collector, own *IPMIConfig) { own.CipherSuite = 1 }, "request.cipher_suite is 1; want 17"},
		{func(_ *model.Collector, own *IPMIConfig) { own.Privilege = "Admin" }, `request.privilege is "Admin"`},
		{func(_ *model.Collector, own *IPMIConfig) { own.Reports = []string{} }, "request.reports is empty"},
		{func(_ *model.Collector, own *IPMIConfig) { own.Reports = []string{"fans"} }, `request.reports has "fans"`},
		{func(_ *model.Collector, own *IPMIConfig) { own.Reports = []string{"sel", "sel"} }, "request.reports lists sel twice"},
		{func(_ *model.Collector, own *IPMIConfig) { own.KgFile = "/keys/{{param_bmc}}" }, "has a placeholder"},
	} {
		col, own := &model.Collector{Name: "ipmi", Request: model.RequestConfig{Type: fetch.RequestTypeIPMI, Username: "monitor", PasswordFile: "/p"}}, IPMIConfig{}
		c.edit(col, &own)
		col.Request.Own = own
		if err := fetch.ValidateRequest(col); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v, want %q", err, c.want)
		}
	}
	for target, want := range map[string]string{
		"bmc.example.com":     "ipmi://bmc.example.com:623",
		"10.0.0.5:6230":       "ipmi://10.0.0.5:6230",
		"[2001:db8::1]":       "ipmi://[2001:db8::1]:623",
		"2001:db8::1":         "ipmi://[2001:db8::1]:623",
		"ipmi://bmc":          "has the scheme ipmi://",
		"admin@bmc":           "has a user in it",
		"bmc/sensors":         "has a path or a query",
		"bmc:0":               `has the port "0"`,
		"bmc.example.com:623": "ipmi://bmc.example.com:623",
	} {
		label, err := ipmiTarget{}.Label(target)
		if got := label + errString(err); !strings.Contains(got, want) {
			t.Errorf("%q: %q, want %q", target, got, want)
		}
	}
	password := testutil.WriteFile(t, "password", "a-password-of-21-byte")
	c := ipmiCollector(t, "x", func(c *model.Collector, _ *IPMIConfig) { c.Request.PasswordFile = password })
	if _, _, err := ipmiCredentials(c); err == nil || !strings.Contains(err.Error(), "is 21 bytes, and IPMI 2.0 takes at most 20") {
		t.Errorf("a password of 21 bytes: %v", err)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A raw reading converts as § 36.3 says, in the record's format, with its
// M, B and exponents and its linearization; an ID string reads in each of
// its kinds; and a unit is its base unit with its modifier and rate.
func TestTheSDRConversions(t *testing.T) {
	for _, c := range []struct {
		sdr  ipmiSDR
		raw  byte
		want float64
	}{
		{ipmiSDR{analog: true, m: 1}, 200, 200},
		{ipmiSDR{analog: true, format: 2, m: 1}, 0xf6, -10},
		{ipmiSDR{analog: true, format: 1, m: 1}, 0xf6, -9},
		{ipmiSDR{analog: true, format: 1, m: 1}, 0xff, 0},
		{ipmiSDR{analog: true, m: 6, k2: -2}, 200, 12},
		{ipmiSDR{analog: true, m: 1, b: 5, k1: 1, k2: -1}, 10, 6},
		{ipmiSDR{analog: true, m: 1, linearization: 0x0a}, 16, 4},
		{ipmiSDR{analog: true, m: -2}, 3, -6},
	} {
		if got, ok := c.sdr.value(c.raw); !ok || got != c.want {
			t.Errorf("%+v of %#x: %v %v, want %v", c.sdr, c.raw, got, ok, c.want)
		}
	}
	if _, ok := (ipmiSDR{m: 1}).value(1); ok {
		t.Error("a record without an analog reading converted one")
	}
	if got := signExtend(0x3ff, 10); got != -1 {
		t.Errorf("signExtend(0x3ff, 10) = %d", got)
	}
	for kind, c := range map[byte]struct {
		b    []byte
		want string
	}{
		3: {[]byte("CPU1 Temp\x00"), "CPU1 Temp"},
		1: {[]byte{0x12, 0xb3}, "12-3"},
		2: {[]byte{0x29, 0xdc, 0xa6}, "IPMI"},
	} {
		if got := ipmiIDString(kind, c.b); got != c.want {
			t.Errorf("kind %d: %q, want %q", kind, got, c.want)
		}
	}
	for _, c := range []struct {
		units1, base, modifier byte
		want                   string
	}{
		{0x00, 1, 0, "degrees C"},
		{0x01, 0, 0, "percent"},
		{0x02, 6, 24, "Watts/hour"},
		{0x18, 85, 0, "packets per second"},
		{0x00, 200, 0, "unit 200"},
	} {
		if got := ipmiUnit(c.units1, c.base, c.modifier); got != c.want {
			t.Errorf("ipmiUnit(%#x, %d, %d) = %q, want %q", c.units1, c.base, c.modifier, got, c.want)
		}
	}
	if got := []string{alphaSuffix(0), alphaSuffix(25), alphaSuffix(26)}; !slices.Equal(got, []string{"A", "Z", "AA"}) {
		t.Errorf("alpha suffixes %v", got)
	}
}
