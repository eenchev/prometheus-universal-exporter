package kafka

import (
	"crypto/sha256"
	"crypto/sha512"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
)

// The SASL logins of a kafka scrape. After ApiVersions, a connection asks
// for its mechanism with SaslHandshake, then sends each of the
// mechanism's messages in a SaslAuthenticate and reads the broker's in its
// answer:
//
//   - PLAIN sends the user and the password in one message (RFC 4616);
//   - SCRAM-SHA-256 and SCRAM-SHA-512 prove the password without sending
//     it, and check that the broker knows it too (RFC 5802, RFC 7677);
//   - OAUTHBEARER sends a token (RFC 7628), read from bearer_token_file;
//   - AWS_MSK_IAM sends, as OAUTHBEARER, a token signed with the AWS
//     credentials the SDK finds, as Amazon MSK takes (internal/fetch/kafkaawsiam.go).

// The mechanisms, as request.sasl_mechanism and Kafka write them.
const (
	kafkaPlain       = "PLAIN"
	kafkaScram256    = "SCRAM-SHA-256"
	kafkaScram512    = "SCRAM-SHA-512"
	kafkaOAuthBearer = "OAUTHBEARER"
	kafkaAWSMSKIAM   = "AWS_MSK_IAM"
)

// kafkaMechanisms are the mechanisms a collector may name.
var kafkaMechanisms = []string{kafkaPlain, kafkaScram256, kafkaScram512, kafkaOAuthBearer, kafkaAWSMSKIAM}

// kafkaLogin is what a connection logs in with: a mechanism and its
// credential, or no mechanism for a cluster without a login.
type kafkaLogin struct {
	mechanism string
	username  string
	password  string
	token     string
}

// kafkaWireMechanism is the mechanism a login asks the broker for:
// AWS_MSK_IAM's is OAUTHBEARER.
func kafkaWireMechanism(mechanism string) string {
	if mechanism == kafkaAWSMSKIAM {
		return kafkaOAuthBearer
	}
	return mechanism
}

// login runs the SASL exchange of l on c.
func (c *kafkaConn) login(l kafkaLogin, authenticateVersion int16) error {
	wire := kafkaWireMechanism(l.mechanism)
	w := kafkaWriter{}
	w.string(wire)
	r, err := c.roundTrip(kafkaSaslHandshake, kafkaSaslHandshake.version, w.b)
	if err != nil {
		return err
	}
	code := r.int16()
	n := r.array(2)
	enabled := make([]string, 0, n)
	for range n {
		enabled = append(enabled, r.string())
	}
	if err := c.decoded(kafkaSaslHandshake, r); err != nil {
		return err
	}
	switch {
	case code != 0 && len(enabled) == 0 && l.mechanism == kafkaAWSMSKIAM:
		return fmt.Errorf("%s takes no SASL login on this listener (%s), as MSK's listeners without IAM access control do: reach port 9098 of a cluster with IAM access control, or leave request.sasl_mechanism out", c.broker, kafkaError(code))
	case code != 0 && len(enabled) == 0:
		// A listener without SASL answers so, as Kafka's PLAINTEXT and SSL
		// listeners do.
		return fmt.Errorf("%s takes no SASL login on this listener (%s): leave request.username, password_file and bearer_token_file out, or reach a listener that takes one", c.broker, kafkaError(code))
	case code != 0:
		if wire != l.mechanism {
			return fmt.Errorf("%s does not take the SASL mechanism %s, which %s logs in with (%s); it takes %s: reach the listener of IAM's logins, port 9098 on MSK", c.broker, wire, l.mechanism, kafkaError(code), fetch.BrokerSaid(strings.Join(enabled, ", ")))
		}
		return fmt.Errorf("%s does not take the SASL mechanism %s (%s); it takes %s: set request.sasl_mechanism to one of them", c.broker, l.mechanism, kafkaError(code), fetch.BrokerSaid(strings.Join(enabled, ", ")))
	}
	authenticate := func(message []byte) ([]byte, error) {
		w := kafkaWriter{}
		w.bytes(message)
		r, err := c.roundTrip(kafkaSaslAuthenticate, authenticateVersion, w.b)
		if err != nil {
			return nil, err
		}
		code := r.int16()
		said, _ := r.nullableString()
		answer := r.bytes()
		if authenticateVersion >= 1 {
			// How long the session lasts, as until its token expires; 0 for
			// ever. The broker ends a connection used after it, so a kept
			// one is replaced while some of it is left.
			if lifetime := r.int64(); lifetime > 0 && r.err == nil {
				c.expires = time.Now().Add(time.Duration(min(lifetime, math.MaxInt64/int64(time.Millisecond))) * time.Millisecond / 20 * 17)
			}
		}
		if err := c.decoded(kafkaSaslAuthenticate, r); err != nil {
			return nil, err
		}
		if code != 0 {
			if said == "" {
				said = kafkaError(code)
			}
			return nil, fmt.Errorf("%s refused the %s login of %s: %s", c.broker, l.mechanism, kafkaLoginName(l), fetch.BrokerSaid(said))
		}
		return answer, nil
	}
	switch l.mechanism {
	case kafkaPlain:
		_, err := authenticate([]byte("\x00" + l.username + "\x00" + l.password))
		return err
	case kafkaOAuthBearer, kafkaAWSMSKIAM:
		answer, err := authenticate([]byte("n,,\x01auth=Bearer " + l.token + "\x01\x01"))
		if err != nil || len(answer) == 0 {
			return err
		}
		// A token the broker does not take is answered with an error, as
		// JSON, in place of the empty answer of a login done (RFC 7628,
		// 3.2.2); the client ends the exchange with %x01, which the broker
		// then fails.
		_, _ = authenticate([]byte{1})
		return fmt.Errorf("%s refused the %s login of %s: %s", c.broker, l.mechanism, kafkaLoginName(l), fetch.BrokerSaid(string(answer)))
	}
	return c.scram(l, authenticate)
}

// kafkaLoginName names the account of a login in a refusal: its user, the
// token, or the AWS credentials that signed one.
func kafkaLoginName(l kafkaLogin) string {
	switch l.mechanism {
	case kafkaOAuthBearer:
		return "the token"
	case kafkaAWSMSKIAM:
		return "the AWS credentials"
	}
	return strconv.Quote(l.username)
}

// scram runs a SCRAM login (fetch.SCRAMLogin) over SaslAuthenticate.
func (c *kafkaConn) scram(l kafkaLogin, authenticate func([]byte) ([]byte, error)) error {
	newHash := sha256.New
	if l.mechanism == kafkaScram512 {
		newHash = sha512.New
	}
	login := fetch.SCRAMLogin{Peer: c.broker, Mechanism: l.mechanism, Username: l.username, Password: l.password, Hash: newHash, Protocol: errKafkaProtocol}
	return login.Run(authenticate)
}
