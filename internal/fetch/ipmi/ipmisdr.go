package ipmi

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The sensors (IPMI 2.0 § 43): the BMC's Sensor Data Record repository
// describes each sensor, its number, name, type and how its raw reading
// converts to a value in its unit, and Get Sensor Reading gives the raw
// reading and its state. The repository rarely changes and takes several
// requests a record to read, so what was read of it is kept, by collector
// and target, while the repository's record count and its last addition
// and erase stay the same.

const (
	sdrFullSensor    = 0x01
	sdrCompactSensor = 0x02
	// sdrHeader is a record's header: its ID, version, type and length.
	sdrHeader = 5
	// sdrChunk is how much of a record is asked for at once of a BMC that
	// cannot answer a whole record (completion code 0xca).
	sdrChunk = 16
	// sdrMaxRecords bounds the records a repository is read for, far over
	// the few hundred a server's BMC has, and sdrMaxReservations the
	// reservations a walk takes, each cancelled by a change of the
	// repository while it is read.
	sdrMaxRecords      = 4096
	sdrMaxReservations = 5
	sdrLastRecord      = 0xffff
	// sdrRefusalsNamed is how many refused records are named among errors.
	sdrRefusalsNamed = 10
	// sdrUnknownTime is the timestamp of an addition or erase the BMC does
	// not know.
	sdrUnknownTime = 0xffffffff
)

// ipmiSDR is what a record says of one sensor.
type ipmiSDR struct {
	name           string
	number, lun    byte
	owner          byte
	entityID       byte
	entityInstance byte
	sensorType     byte
	readingType    byte
	// analog says the record converts the raw reading to a value: a full
	// record whose reading is a number, and how.
	analog        bool
	format        byte // unsigned 0, one's complement 1, two's complement 2
	linearization byte
	m, b, k1, k2  int
	unit          string
}

// ipmiSDRStamp is what says the repository is the one read before: its
// record count, and when a record was last added and erased.
type ipmiSDRStamp struct {
	count         uint16
	added, erased uint32
}

// known says the BMC dates its repository's changes, so that a stamp can
// stand for its contents.
func (s ipmiSDRStamp) known() bool {
	return s.added != 0 && s.added != sdrUnknownTime || s.erased != 0 && s.erased != sdrUnknownTime
}

// ipmiSDRCache keeps the records read of each target, by collector and
// target, with the stamp they were read at.
var ipmiSDRCache = newIPMICache[ipmiSDRStamp](func(read ipmiSDRs) int { return len(read.sensors) + len(read.refused) })

// ccPassing are the completion codes of a state of the BMC that passes: busy,
// timed out, no answer to give, an update and its start.
var ccPassing = []byte{0xc0, 0xc3, 0xce, 0xd0, 0xd1, 0xd2}

// ipmiSDRs is what a walk of the repository read: the sensors its records
// describe, and why the BMC refused the body of each record it did, the first
// sdrRefusalsNamed of them.
type ipmiSDRs struct {
	sensors  []ipmiSDR
	refused  []string
	refusals int
	// passing says that a refusal was one the BMC may take back with its
	// repository unchanged (ccPassing), so that what was read is not kept.
	passing bool
}

// refuse notes that a record's body was refused with code.
func (r *ipmiSDRs) refuse(code byte, said error) {
	if r.refusals++; r.refusals <= sdrRefusalsNamed {
		r.refused = append(r.refused, said.Error())
	}
	r.passing = r.passing || slices.Contains(ccPassing, code)
}

// errors are the refusals as the document's errors say them.
func (r *ipmiSDRs) errors() []string {
	if more := r.refusals - len(r.refused); more > 0 {
		return append(slices.Clone(r.refused), fmt.Sprintf("and %d more sensor data records were refused", more))
	}
	return r.refused
}

// ipmiCache keeps what was read of each target, by collector and target,
// and the stamp that says it is still the BMC's; one not read for
// ipmiCacheIdle is dropped, and past ipmiCacheTargets and one for each static
// target, or ipmiCacheRecords of them all, the least recently read is.
type ipmiCache[S comparable, T any] struct {
	sync.Mutex
	targets map[string]*ipmiKept[S, T]
	// count is how many records a value has, and records how many are kept.
	count   func(T) int
	records int
}

type ipmiKept[S comparable, T any] struct {
	stamp S
	value T
	used  time.Time
}

const (
	ipmiCacheIdle    = time.Hour
	ipmiCacheTargets = 1000
	// ipmiCacheRecords is room for a few hundred records of each target, as
	// BMCs have, in some 100 MiB. A target may answer up to sdrMaxRecords.
	ipmiCacheRecords = 400_000
)

func newIPMICache[S comparable, T any](count func(T) int) *ipmiCache[S, T] {
	return &ipmiCache[S, T]{targets: map[string]*ipmiKept[S, T]{}, count: count}
}

// dropLocked forgets key.
func (c *ipmiCache[S, T]) dropLocked(key string) {
	if kept := c.targets[key]; kept != nil {
		c.records -= c.count(kept.value)
		delete(c.targets, key)
	}
}

// get is what is kept of key and its stamp; false when nothing is.
func (c *ipmiCache[S, T]) get(key string, now time.Time) (stamp S, value T, ok bool) {
	c.Lock()
	defer c.Unlock()
	kept := c.targets[key]
	if kept == nil || now.Sub(kept.used) > ipmiCacheIdle {
		return stamp, value, false
	}
	kept.used = now
	return kept.stamp, kept.value, true
}

// keep keeps value as key's, read at stamp.
func (c *ipmiCache[S, T]) keep(key string, stamp S, value T, now time.Time) {
	c.Lock()
	defer c.Unlock()
	for k, kept := range c.targets {
		if now.Sub(kept.used) > ipmiCacheIdle {
			c.dropLocked(k)
		}
	}
	c.dropLocked(key)
	records := c.count(value)
	for len(c.targets) > 0 && (len(c.targets) >= ipmiCacheTargets+fetch.StaticTargets() || c.records+records > ipmiCacheRecords) {
		oldest, _ := fetch.OldestEntry(c.targets, func(kept *ipmiKept[S, T]) time.Time { return kept.used }, nil)
		c.dropLocked(oldest)
	}
	c.records += records
	c.targets[key] = &ipmiKept[S, T]{stamp: stamp, value: value, used: now}
}

// sensorRecords returns the sensors' records: those kept of key when the
// repository has not changed, else read now. cached says they were kept.
func (s *ipmiSession) sensorRecords(ctx context.Context, key string) (records ipmiSDRs, cached bool, err error) {
	info, err := s.command(ctx, netFnStorage, cmdGetSDRRepositoryInfo, 0, nil, "Get SDR Repository Info")
	if err != nil {
		return records, false, err
	}
	if info.code != 0 || len(info.data) < 13 {
		return records, false, s.failed("Get SDR Repository Info", info, 13)
	}
	stamp := ipmiSDRStamp{count: binary.LittleEndian.Uint16(info.data[1:]), added: binary.LittleEndian.Uint32(info.data[5:]), erased: binary.LittleEndian.Uint32(info.data[9:])}
	if stamp.count == 0 {
		return records, false, nil // an empty repository, whose record 0 is not present
	}
	now := time.Now()
	if stamp.known() {
		if kept, records, ok := ipmiSDRCache.get(key, now); ok && kept == stamp {
			return records, true, nil
		}
	}
	records, err = s.walkSDRs(ctx)
	if err != nil {
		return ipmiSDRs{}, false, err
	}
	if stamp.known() && !records.passing {
		ipmiSDRCache.keep(key, stamp, records, now)
	}
	return records, false, nil
}

// walkSDRs reads every record of the repository, from the first to the
// one whose next is 0xffff, under a reservation, which is taken again when
// a change of the repository cancels it. A record whose body the BMC refuses
// is passed over, since its header names the next; one whose header it refuses
// ends the walk.
func (s *ipmiSession) walkSDRs(ctx context.Context) (ipmiSDRs, error) {
	var reservation []byte
	reservations := 0
	reserve := func() error {
		if reservations++; reservations > sdrMaxReservations {
			return fmt.Errorf("the SDR repository of %s changed %d times while it was read", s.address, sdrMaxReservations)
		}
		answer, err := s.command(ctx, netFnStorage, cmdReserveSDRRepository, 0, nil, "Reserve SDR Repository")
		if err != nil {
			return err
		}
		if answer.code != 0 || len(answer.data) < 2 {
			return s.failed("Reserve SDR Repository", answer, 2)
		}
		reservation = answer.data[:2]
		return nil
	}
	if err := reserve(); err != nil {
		return ipmiSDRs{}, err
	}
	whole := true // the BMC answers a record's body at once
	var records ipmiSDRs
	seen := map[uint16]bool{}
	for id := uint16(0); id != sdrLastRecord; {
		if seen[id] || len(seen) >= sdrMaxRecords {
			return ipmiSDRs{}, fmt.Errorf("the SDR repository of %s lists record %d twice, or more than %d records", s.address, id, sdrMaxRecords)
		}
		seen[id] = true
		read := func(offset, count byte) (next uint16, data []byte, code byte, err error) {
			request := append(binary.LittleEndian.AppendUint16(append([]byte{}, reservation...), id), offset, count)
			answer, err := s.command(ctx, netFnStorage, cmdGetSDR, 0, request, fmt.Sprintf("Get SDR of record %d", id))
			if err != nil {
				return 0, nil, 0, err
			}
			if answer.code != 0 {
				return 0, nil, answer.code, nil
			}
			if len(answer.data) < 2+int(count) {
				return 0, nil, 0, fmt.Errorf("%s answered Get SDR of record %d with %d bytes, fewer than the %d asked for", s.address, id, len(answer.data)-2, count)
			}
			return binary.LittleEndian.Uint16(answer.data), answer.data[2 : 2+int(count)], 0, nil
		}
		var next uint16
		var record []byte
		for record == nil {
			n, header, code, err := read(0, sdrHeader)
			if err != nil {
				return ipmiSDRs{}, err
			}
			if code == ccReservationCanceled {
				if err := reserve(); err != nil {
					return ipmiSDRs{}, err
				}
				continue
			}
			if code != 0 {
				return ipmiSDRs{}, s.failed(fmt.Sprintf("Get SDR of record %d", id), ipmiAnswer{code: code}, 0)
			}
			next, record = n, header
			refused := false
			for left := int(header[4]); left > 0 && record != nil && !refused; {
				count := left
				if !whole {
					count = min(left, sdrChunk)
				}
				_, part, code, err := read(byte(len(record)), byte(count)) //nolint:gosec // G115: a record is at most 5+255 bytes
				switch {
				case err != nil:
					return ipmiSDRs{}, err
				case code == ccReservationCanceled:
					if err := reserve(); err != nil {
						return ipmiSDRs{}, err
					}
					record = nil
				case code == ccCannotReturnBytes && whole:
					whole = false
				case code != 0:
					records.refuse(code, s.failed(fmt.Sprintf("Get SDR of record %d", id), ipmiAnswer{code: code}, 0))
					refused, record = true, record[:0]
				default:
					record = append(record, part...)
					left -= count
				}
			}
		}
		records.sensors = append(records.sensors, parseSDR(record)...)
		id = next
	}
	return records, nil
}

// parseSDR reads a full or compact sensor record (IPMI 2.0 § 43.1, § 43.2)
// as the sensors it describes: one, or, for a compact record shared by
// several, each of them. Any other record describes no sensor.
func parseSDR(r []byte) []ipmiSDR {
	if len(r) < sdrHeader {
		return nil
	}
	var idAt int
	switch r[3] {
	case sdrFullSensor:
		idAt = 47
	case sdrCompactSensor:
		idAt = 31
	default:
		return nil
	}
	if len(r) < idAt+1 {
		return nil
	}
	sensor := ipmiSDR{
		owner: r[5], lun: r[6] & 3, number: r[7], entityID: r[8], entityInstance: r[9],
		sensorType: r[12], readingType: r[13], unit: ipmiUnit(r[20], r[21], r[22]),
	}
	idLength := int(r[idAt] & 0x1f)
	if len(r) < idAt+1+idLength {
		idLength = len(r) - idAt - 1
	}
	sensor.name = ipmiIDString(r[idAt]>>6, r[idAt+1:idAt+1+idLength])
	if r[3] == sdrFullSensor {
		sensor.format = r[20] >> 6
		sensor.linearization = r[23] & 0x7f
		sensor.analog = sensor.format != 3 && sensor.linearization <= 0x0b
		sensor.m = signExtend(int(r[24])|int(r[25]>>6)<<8, 10)
		sensor.b = signExtend(int(r[26])|int(r[27]>>6)<<8, 10)
		sensor.k2 = signExtend(int(r[29]>>4), 4)
		sensor.k1 = signExtend(int(r[29]&0x0f), 4)
		return []ipmiSDR{sensor}
	}
	// A compact record shared by count sensors, numbered on from its own,
	// each name given a numeric or alphabetic suffix from offset.
	count := int(r[23] & 0x0f)
	if count <= 1 {
		return []ipmiSDR{sensor}
	}
	alpha, offset, instances := r[23]>>4&3 == 1, int(r[24]&0x7f), r[24]&0x80 != 0
	sensors := make([]ipmiSDR, 0, count)
	for i := range count {
		shared := sensor
		shared.number = sensor.number + byte(i) //nolint:gosec // G115: at most 15 sensors share a record
		if instances {
			shared.entityInstance = sensor.entityInstance + byte(i) //nolint:gosec // G115: as above
		}
		if alpha {
			shared.name = sensor.name + alphaSuffix(offset+i)
		} else {
			shared.name = sensor.name + strconv.Itoa(offset+i)
		}
		sensors = append(sensors, shared)
	}
	return sensors
}

// alphaSuffix is n as a compact record's alphabetic modifier: A to Z, then
// AA, AB, …
func alphaSuffix(n int) string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	if n < 26 {
		return letters[n : n+1]
	}
	return alphaSuffix(n/26-1) + letters[n%26:n%26+1]
}

// signExtend reads the bits low bits of v as a two's complement number.
func signExtend(v, bits int) int {
	if v&(1<<(bits-1)) != 0 {
		return v - 1<<bits
	}
	return v
}

// ipmiIDString reads a record's ID string of kind (§ 43.15): 8-bit
// ASCII and Latin-1, BCD plus or 6-bit packed ASCII; Unicode, which no
// BMC writes, is read as Latin-1.
func ipmiIDString(kind byte, b []byte) string {
	var out []rune
	switch kind {
	case 1: // BCD plus: two characters a byte
		const bcd = "0123456789 -.:,_"
		for _, c := range b {
			out = append(out, rune(bcd[c>>4]), rune(bcd[c&0x0f]))
		}
	case 2: // 6-bit packed ASCII: four characters in three bytes
		var bits, n uint
		for _, c := range b {
			bits |= uint(c) << n
			for n += 8; n >= 6; n -= 6 {
				out = append(out, rune(0x20+bits&0x3f))
				bits >>= 6
			}
		}
	default:
		for _, c := range b {
			out = append(out, rune(c))
		}
	}
	name := strings.TrimRight(string(out), "\x00 ")
	return fetch.WithoutControls(name)
}

// value converts a raw reading to the sensor's value (§ 36.3):
// L[(M*x + B*10^K1) * 10^K2], with x read as the record's format and L its
// linearization; false for a reading it does not convert.
func (sdr ipmiSDR) value(raw byte) (float64, bool) {
	if !sdr.analog {
		return 0, false
	}
	var x float64
	switch sdr.format {
	case 1:
		x = float64(int8(raw)) //nolint:gosec // G115: the byte's bits
		if raw&0x80 != 0 {
			x++ // one's complement: 0xff is -0
		}
	case 2:
		x = float64(int8(raw)) //nolint:gosec // G115: the byte's bits
	default:
		x = float64(raw)
	}
	y := (float64(sdr.m)*x + float64(sdr.b)*math.Pow10(sdr.k1)) * math.Pow10(sdr.k2)
	switch sdr.linearization {
	case 0x01:
		y = math.Log(y)
	case 0x02:
		y = math.Log10(y)
	case 0x03:
		y = math.Log2(y)
	case 0x04:
		y = math.Exp(y)
	case 0x05:
		y = math.Pow(10, y)
	case 0x06:
		y = math.Exp2(y)
	case 0x07:
		y = 1 / y
	case 0x08:
		y *= y
	case 0x09:
		y = y * y * y
	case 0x0a:
		y = math.Sqrt(y)
	case 0x0b:
		y = math.Cbrt(y)
	}
	if math.IsNaN(y) || math.IsInf(y, 0) {
		return 0, false
	}
	// The record's factors are decimal; their binary product is rounded to
	// the reading's precision, so 0.1*3 reads 0.3.
	rounded, _ := strconv.ParseFloat(strconv.FormatFloat(y, 'g', 12, 64), 64)
	return rounded, true
}

// ipmiUnit is a record's unit (§ 43.17): its base unit, its modifier unit
// divided or multiplied in, its rate, and percent.
func ipmiUnit(units1, base, modifier byte) string {
	unit := ipmiUnitName(base)
	switch units1 >> 1 & 3 {
	case 1:
		unit += "/" + ipmiUnitName(modifier)
	case 2:
		unit += "*" + ipmiUnitName(modifier)
	}
	if rate := units1 >> 3 & 7; rate >= 1 && rate <= 6 {
		unit += " per " + [...]string{"", "microsecond", "millisecond", "second", "minute", "hour", "day"}[rate]
	}
	if units1&1 != 0 {
		if unit == "unspecified" {
			return "percent"
		}
		return "percent " + unit
	}
	return unit
}

// ipmiUnitName names a unit code as ipmitool does.
func ipmiUnitName(code byte) string {
	if int(code) < len(ipmiUnits) {
		return ipmiUnits[code]
	}
	return "unit " + strconv.Itoa(int(code))
}

var ipmiUnits = [...]string{
	"unspecified", "degrees C", "degrees F", "degrees K", "Volts", "Amps", "Watts", "Joules", "Coulombs", "VA",
	"Nits", "lumen", "lux", "Candela", "kPa", "PSI", "Newton", "CFM", "RPM", "Hz",
	"microsecond", "millisecond", "second", "minute", "hour", "day", "week", "mil", "inches", "feet",
	"cu in", "cu feet", "mm", "cm", "m", "cu cm", "cu m", "liters", "fluid ounce", "radians",
	"steradians", "revolutions", "cycles", "gravities", "ounce", "pound", "ft-lb", "oz-in", "gauss", "gilberts",
	"henry", "millihenry", "farad", "microfarad", "ohms", "siemens", "mole", "becquerel", "PPM", "reserved",
	"Decibels", "DbA", "DbC", "gray", "sievert", "color temp deg K", "bit", "kilobit", "megabit", "gigabit",
	"byte", "kilobyte", "megabyte", "gigabyte", "word", "dword", "qword", "line", "hit", "miss",
	"retry", "reset", "overflow", "underrun", "collision", "packets", "messages", "characters", "error", "correctable error",
	"uncorrectable error", "fatal error", "grams",
}

// ipmiSensorTypes name the sensor types (§ 42.2, table 42-3).
var ipmiSensorTypes = [...]string{
	"reserved", "temperature", "voltage", "current", "fan", "physical_security", "platform_security", "processor",
	"power_supply", "power_unit", "cooling_device", "other_units_based_sensor", "memory", "drive_slot", "post_memory_resize",
	"system_firmware_progress", "event_logging_disabled", "watchdog_1", "system_event", "critical_interrupt",
	"button_switch", "module_board", "microcontroller_coprocessor", "add_in_card", "chassis", "chip_set", "other_fru",
	"cable_interconnect", "terminator", "system_boot_restart_initiated", "boot_error", "base_os_boot_installation_status",
	"os_stop_shutdown", "slot_connector", "system_acpi_power_state", "watchdog_2", "platform_alert", "entity_presence",
	"monitor_asic_ic", "lan", "management_subsystem_health", "battery", "session_audit", "version_change", "fru_state",
}

// ipmiSensorType names a sensor type: oem for 0xc0 on, as § 42.2 reserves
// them, and other for a code past the table.
func ipmiSensorType(code byte) string {
	switch {
	case code >= 0xc0:
		return "oem"
	case int(code) < len(ipmiSensorTypes):
		return ipmiSensorTypes[code]
	}
	return "other"
}

// ipmiReadingType names an event/reading type code (§ 42.1): threshold,
// generic discrete, sensor-specific or OEM.
func ipmiReadingType(code byte) string {
	switch {
	case code == 0x01:
		return "threshold"
	case code >= 0x02 && code <= 0x0c:
		return "discrete"
	case code == 0x6f:
		return "sensor_specific"
	case code >= 0x70 && code <= 0x7f:
		return "oem"
	}
	return "unspecified"
}
