//go:build select_request_types && !request_type_amqp && !request_type_bacnet && !request_type_dns && !request_type_ftp && !request_type_gcpmonitoring && !request_type_graphite && !request_type_grpc && !request_type_http && !request_type_icmp && !request_type_imap && !request_type_ipmi && !request_type_jmx && !request_type_kafka && !request_type_kubernetes && !request_type_ldap && !request_type_localfile && !request_type_modbus && !request_type_modbusrtu && !request_type_mongodb && !request_type_mqtt && !request_type_nats && !request_type_ntp && !request_type_opcua && !request_type_pop3 && !request_type_radius && !request_type_redis && !request_type_s3file && !request_type_sip && !request_type_smtp && !request_type_snmp && !request_type_sql && !request_type_sshexec && !request_type_sshfile && !request_type_tcp && !request_type_tlscert && !request_type_websocket && !request_type_whois

package fetch

// A build with -tags select_request_types keeps only the request types named by
// request_type_<name> tags. With none of them, every collector would fail
// validation, so the build fails instead, on the undefined name below.
//
// When a request type is added, its tag joins the constraint above; a test
// keeps the constraint and KnownRequestTypes in step.
var _ = select_request_types_needs_at_least_one_request_type_tag
