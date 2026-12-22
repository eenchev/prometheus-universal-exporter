package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"
)

// Identity names what the export of o is sent as and where: a digest of the
// endpoint, the service name and the attributes of the resource that every
// export carries. Two processes of one Identity push their series to one
// backend as one resource, which then takes them for one writer and mixes
// them. It is "" while the export is off.
//
// The endpoint counts by its scheme, host and path alone, and the headers do
// not count at all, so the digest is made of nothing that authenticates.
func (o OTLPConfig) Identity() string {
	if !o.Enabled || o.Endpoint == "" {
		return ""
	}
	endpoint := ""
	if u, err := url.Parse(o.Endpoint); err == nil {
		endpoint = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + u.Path
	}
	attributes := map[string]string{}
	for key, value := range o.ResourceAttributes {
		if value != "" {
			attributes[key] = value
		}
	}
	if e := o.ExporterInstance; e.Enabled && e.Attribute != "" && e.Value != "" {
		attributes[e.Attribute] = e.Value
	}
	// A map is written with its keys sorted, so the text is one for one
	// resource.
	text, err := json.Marshal([]any{endpoint, o.ServiceName, attributes})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:OTLPIdentityLength/2])
}

// OTLPIdentityLength is how many characters an Identity has.
const OTLPIdentityLength = 32
