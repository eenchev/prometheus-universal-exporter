package main

// The warehouses' machines, as industrial protocols show them. Each reads
// the same world as the warehouses' InfluxDB telemetry (world.go):
//
//   - a Modbus TCP gateway with each warehouse's cold-room controller and
//     energy meter behind it, one unit a warehouse: the cold zone's
//     temperature and humidity and the power drawn are the telemetry's, and
//     the meter's energy is the power drawn added up since the world began;
//   - an MQTT broker with the loading docks' door sensors and the
//     forklifts' batteries, as retained messages: the docks open are the
//     telemetry's;
//   - an OPC UA server on each warehouse's packing line: the parcels it
//     packed are the warehouse's share of the orders, ten minutes later
//     (fulfilment.go).

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch/opcuawire"
)

// Ports of the industrial fakes: Modbus off its 502, which needs root, and
// the packing lines' OPC UA servers from opcuaPort + 1, one a warehouse.
const (
	modbusPort = 5020
	mqttPort   = 1883
	opcuaPort  = 4840
)

// The cold rooms' set point, in °C: the compressor runs above it, and the
// controller raises its alarm 0.8 °C above it.
const setPoint = 4.0

// powerPeriod is the period of a warehouse's power draw, in seconds.
const powerPeriod = 1800

// coldTemperature, coldHumidity, powerDraw and docksOpen are a warehouse's,
// i its index in warehouses, for its telemetry (world.go) and its machines
// here alike. They move slowly, over a quarter to half an hour, so a
// machine scraped seconds after the telemetry reads nearly the same.
func coldTemperature(i int) float64 { return 3 + 2*wave(900, float64(i)) }
func coldHumidity(i int) float64    { return 55 + 10*wave(1200, float64(i)) }
func powerDraw(i int) float64       { return 40 + 25*wave(powerPeriod, float64(i)) }
func docksOpen(i int) int           { return int(6*wave(1800, float64(i)) + 0.5) }

// energyWh is the energy a warehouse drew since the world began, in Wh:
// powerDraw added up over time.
func energyWh(i int) float64 {
	t, p, phase := worldSeconds(), float64(powerPeriod), float64(i)
	// The integral of 0.5 + 0.5 sin(2πt/p + phase) from 0 to t.
	waves := 0.5*t - 0.5*p/(2*math.Pi)*(math.Cos(2*math.Pi*t/p+phase)-math.Cos(phase))
	return (40*t + 25*waves) * 1000 / 3600
}

// --- Modbus TCP ---

// The registers of each unit, a warehouse's devices behind the gateway.
// Input registers: 0 the cold zone's °C (f32), 2 its relative humidity in %
// (f32), 4 the power drawn in kW (f32), 6 the energy drawn in Wh (u32, the
// low register first, as many meters write it). Holding register 0: the
// set point in tenths of a °C. Coil 0: the compressor runs. Discrete input
// 0: the cold room's alarm.
func modbusRegisters(i int, table byte) []uint16 {
	f32 := func(v float64) []uint16 {
		bits := math.Float32bits(float32(v))
		return []uint16{uint16(bits >> 16), uint16(bits)} // #nosec G115 -- the halves of 32 bits
	}
	switch table {
	case 4:
		wh := uint32(energyWh(i)) // #nosec G115 -- a few MWh, far below 2^32 Wh
		regs := append(f32(coldTemperature(i)), f32(coldHumidity(i))...)
		regs = append(regs, f32(powerDraw(i))...)
		return append(regs, uint16(wh), uint16(wh>>16)) // #nosec G115 -- the halves of 32 bits
	case 3:
		return []uint16{uint16(setPoint * 10)}
	}
	return nil
}

func modbusBits(i int, table byte) []bool {
	switch table {
	case 1:
		return []bool{coldTemperature(i) > setPoint}
	case 2:
		return []bool{coldTemperature(i) > setPoint+0.8}
	}
	return nil
}

// serveModbus answers Modbus TCP's read functions (1 to 4) of units 1 to
// 4, the warehouses in their order; another unit is a gateway's exception
// 11, another function exception 1 and an address past the last exception
// 2.
func serveModbus(l net.Listener) error {
	return accept(l, func(conn net.Conn) {
		for {
			head := make([]byte, 7)
			if _, err := io.ReadFull(conn, head); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint16(head[4:6]))
			if n < 2 || n > 253 {
				return
			}
			pdu := make([]byte, n-1)
			if _, err := io.ReadFull(conn, pdu); err != nil {
				return
			}
			answer := modbusAnswer(int(head[6]), pdu)
			out := binary.BigEndian.AppendUint16(head[:4:4], uint16(len(answer)+1)) // #nosec G115 -- at most 253
			out = append(out, head[6])
			if _, err := conn.Write(append(out, answer...)); err != nil {
				return
			}
		}
	})
}

func modbusAnswer(unit int, pdu []byte) []byte {
	fn := pdu[0]
	fail := func(code byte) []byte { return []byte{fn | 0x80, code} }
	if unit < 1 || unit > len(warehouses) {
		return fail(11)
	}
	if fn < 1 || fn > 4 {
		return fail(1)
	}
	if len(pdu) != 5 {
		return fail(3)
	}
	start, count := int(binary.BigEndian.Uint16(pdu[1:3])), int(binary.BigEndian.Uint16(pdu[3:5]))
	if fn <= 2 {
		bits := modbusBits(unit-1, fn)
		if count < 1 || start+count > len(bits) {
			return fail(2)
		}
		out := []byte{fn, byte((count + 7) / 8)} // #nosec G115 -- at most 1 bit, one byte
		packed := make([]byte, (count+7)/8)
		for k := range count {
			if bits[start+k] {
				packed[k/8] |= 1 << (k % 8)
			}
		}
		return append(out, packed...)
	}
	regs := modbusRegisters(unit-1, fn)
	if count < 1 || start+count > len(regs) {
		return fail(2)
	}
	out := []byte{fn, byte(2 * count)} // #nosec G115 -- at most 5 registers
	for _, r := range regs[start : start+count] {
		out = binary.BigEndian.AppendUint16(out, r)
	}
	return out
}

// --- MQTT 3.1.1 ---

// mqttRetained is each topic's retained message now: a door sensor of
// each of a warehouse's six docks, the first docksOpen of them open, and
// the battery of each of its three forklifts, in %, as a bare number.
func mqttRetained() map[string][]byte {
	out := map[string][]byte{}
	for i, w := range warehouses {
		open := docksOpen(i)
		for d := 1; d <= 6; d++ {
			state := "closed"
			if d <= open {
				state = "open"
			}
			body, _ := json.Marshal(map[string]any{"door": state, "dock": d})
			out[fmt.Sprintf("warehouses/%s/docks/%d", w, d)] = body
		}
		for f := 1; f <= 3; f++ {
			out[fmt.Sprintf("warehouses/%s/forklifts/fl-%d/battery", w, f)] = fmt.Appendf(nil, "%.0f", 20+75*wave(600+float64(f)*90, float64(i+f)))
		}
	}
	return out
}

// mqttMatches reports whether topic matches an MQTT topic filter.
func mqttMatches(filter, topic string) bool {
	f, t := strings.Split(filter, "/"), strings.Split(topic, "/")
	for i, level := range f {
		if level == "#" {
			return true
		}
		if i >= len(t) || level != "+" && level != t[i] {
			return false
		}
	}
	return len(f) == len(t)
}

func mqttPacket(first byte, body []byte) []byte {
	out := []byte{first}
	n := len(body)
	for {
		b := byte(n % 128)
		n /= 128
		if n > 0 {
			b |= 0x80
		}
		out = append(out, b)
		if n == 0 {
			break
		}
	}
	return append(out, body...)
}

func mqttString(s string) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...) // #nosec G115 -- the fake's own short topics
}

// serveMQTT is a broker that takes any client and answers a SUBSCRIBE with
// the retained messages of the topics its filters match, at QoS 0. It
// takes no PUBLISH: the sensors are the broker's own.
func serveMQTT(l net.Listener) error {
	return accept(l, func(conn net.Conn) {
		r := bufio.NewReader(conn)
		for {
			first, err := r.ReadByte()
			if err != nil {
				return
			}
			n, shift := 0, 0
			for {
				b, err := r.ReadByte()
				if err != nil || shift > 21 {
					return
				}
				n |= int(b&0x7f) << shift
				shift += 7
				if b&0x80 == 0 {
					break
				}
			}
			body := make([]byte, n)
			if _, err := io.ReadFull(r, body); err != nil {
				return
			}
			var out []byte
			switch first >> 4 {
			case 1: // CONNECT
				out = mqttPacket(0x20, []byte{0, 0})
			case 8: // SUBSCRIBE
				out = mqttSubscribed(body)
			case 10: // UNSUBSCRIBE
				if len(body) < 2 {
					return
				}
				out = mqttPacket(0xb0, body[:2])
			case 12: // PINGREQ
				out = mqttPacket(0xd0, nil)
			case 14: // DISCONNECT
				return
			default:
				continue
			}
			if out == nil {
				return
			}
			if _, err := conn.Write(out); err != nil {
				return
			}
		}
	})
}

// mqttSubscribed is the SUBACK of a SUBSCRIBE, and the retained messages
// its filters match after it.
func mqttSubscribed(body []byte) []byte {
	if len(body) < 2 {
		return nil
	}
	ack := append([]byte{}, body[:2]...)
	var filters []string
	for rest := body[2:]; len(rest) >= 3; {
		n := int(binary.BigEndian.Uint16(rest))
		if len(rest) < 3+n {
			return nil
		}
		filters = append(filters, string(rest[2:2+n]))
		ack = append(ack, 0)
		rest = rest[3+n:]
	}
	out := mqttPacket(0x90, ack)
	retained := mqttRetained()
	topics := make([]string, 0, len(retained))
	for topic := range retained {
		topics = append(topics, topic)
	}
	slices.Sort(topics)
	for _, topic := range topics {
		for _, f := range filters {
			if mqttMatches(f, topic) {
				// PUBLISH, QoS 0, retained.
				out = append(out, mqttPacket(0x31, append(mqttString(topic), retained[topic]...))...)
				break
			}
		}
	}
	return out
}

// --- OPC UA ---

// packingLineValue is a node of a warehouse's packing line: the parcels it
// packed, those waiting, whether it runs and its state, its pace in parcels
// a minute and its three conveyors' currents in A.
func packingLineValue(i int, node string) (any, bool) {
	w := warehouses[i]
	f := fulfilmentAt(w, worldSeconds())
	reg, _ := regionNamed(warehouseRegion(w))
	switch node {
	case "ns=2;s=PackingLine/PackedTotal":
		return float64(f.packed), true
	case "ns=2;s=PackingLine/Waiting":
		return int32(f.ordered - f.packed), true // #nosec G115 -- ten minutes of orders
	case "ns=2;s=PackingLine/Running":
		return true, true
	case "ns=2;s=PackingLine/State":
		return "running", true
	case "ns=2;s=PackingLine/PacePerMinute":
		return math.Round(reg.rate*warehouseShares[w]*60*100) / 100, true
	case "ns=2;s=PackingLine/ConveyorCurrent":
		amps := make([]float64, 3)
		for k := range amps {
			amps[k] = math.Round((2.5+1.5*wave(70+float64(k)*20, float64(i+k)))*100) / 100
		}
		return amps, true
	}
	return nil, false
}

// feedTB is what the OPC UA stand-in needs of a test, for the feed: a
// failure to start ends the feed.
type feedTB struct{}

func (feedTB) Helper()           {}
func (feedTB) Cleanup(func())    {}
func (feedTB) Fatal(args ...any) { panic(fmt.Sprint(args...)) }

// startPackingLines starts each warehouse's packing line's OPC UA server,
// on opcuaPort + 1 and on.
func startPackingLines() {
	for i := range warehouses {
		s := opcuawire.NewStandIn(feedTB{}, func(s *opcuawire.StandIn) {
			s.Addr = fmt.Sprintf("127.0.0.1:%d", opcuaPort+1+i)
			s.Value = func(node string) (any, bool) { return packingLineValue(i, node) }
		})
		slog.Info("a packing line is up", "warehouse", warehouses[i], "url", s.URL)
	}
}

// accept serves each connection of l with serve, for up to a minute, until
// l is closed.
func accept(l net.Listener, serve func(net.Conn)) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(time.Minute))
			serve(conn)
		}()
	}
}

func listen(port int) (net.Listener, error) {
	return new(net.ListenConfig).Listen(context.Background(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
}
