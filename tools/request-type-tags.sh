#!/bin/sh
# Prints the Go build tags that build the exporter with only the request types
# given as a comma-separated list, such as "http", with the sql request
# type's opt-in database drivers given as a second comma-separated list, such
# as "oracle,snowflake", and with the opt-in request types given as a third.
# With no request types, or an empty list, every request type but the
# opt-in ones is built; with no drivers, the sql type has its three default ones (mysql,
# postgres, sqlserver); an opt-in type, one made with make new-request-type
# OPT_IN=1, is built only when the third list, or the first, names it, and the
# third being "all" names every opt-in type of the tree. A
# fourth comma-separated list names opt-in features, each built under a tag
# of its name: discovery_rules, the observers and the rules that make targets
# of their endpoints (docs/DISCOVERY-RULES.md).
#
#   go build -tags "$(tools/request-type-tags.sh http)" .
#   go build -tags "$(tools/request-type-tags.sh '' oracle,snowflake)" .
#   go build -tags "$(tools/request-type-tags.sh '' '' '' discovery_rules)" .
#   go build -tags "$(tools/request-type-tags.sh '' '' all)" .
#
# --list prints the name of every request type of the tree instead, opt-in
# ones included, a line each, sorted: the types a loop over them builds one by
# one.
#
#   tools/request-type-tags.sh --list
#
# Each name must be a request type in this tree: an
# internal/requesttypes/<name>.go, whose build constraint includes it under
# request_type_<name>, an opt-in type's under that tag alone. Each opt-in type must be one: a type of every build
# needs no entry, and naming it is an error. Each driver must be
# an opt-in driver in this tree: an internal/fetch/sql/sqldriver_<name>.go
# built under sql_driver_<name>; a default driver needs no tag. A misspelt name is
# an error rather than a type or a driver silently left out, and so are
# drivers for a build whose request types leave sql out. The snowflake driver
# comes with the minicore_disabled tag, which keeps gosnowflake from writing
# its native library to a temporary directory or ~/.cache/snowflake at start
# and loading it. Run it from the repository root.
set -eu

# every type of the tree: each internal/requesttypes/<name>.go.
every_type() {
	for file in internal/requesttypes/*.go; do
		case "$file" in *_test.go | */doc.go) continue ;; esac
		file=${file##*/}
		printf '%s\n' "${file%.go}"
	done | LC_ALL=C sort
}

if [ "${1:-}" = --list ]; then
	if [ ! -d internal/requesttypes ]; then
		echo "request-type-tags: no internal/requesttypes here; run it from the repository root" >&2
		exit 1
	fi
	every_type
	exit 0
fi

list="${1:-}"
drivers="${2:-}"
optin="${3:-}"
features="${4:-}"

# typefile is the file whose build constraint decides whether a build has a
# request type, in internal/requesttypes.
typefile() {
	printf '%s\n' "internal/requesttypes/$1.go"
}

tags=""
if [ -n "$list" ]; then
	tags="select_request_types"
	for type in $(printf '%s' "$list" | tr ',' ' '); do
		if ! grep -qx -e "//go:build !select_request_types || request_type_${type}" -e "//go:build request_type_${type}" "$(typefile "$type")" 2>/dev/null; then
			echo "request-type-tags: no request type \"${type}\"" >&2
			exit 1
		fi
		case ",${tags}," in
		*",request_type_${type},"*) ;;
		*) tags="${tags},request_type_${type}" ;;
		esac
	done
fi

if [ -n "$drivers" ]; then
	case ",${tags}," in
	",," | *",request_type_sql,"*) ;;
	*)
		echo "request-type-tags: SQL drivers \"${drivers}\" need the sql request type, which the request types \"${list}\" leave out" >&2
		exit 1
		;;
	esac
	for driver in $(printf '%s' "$drivers" | tr ',' ' '); do
		if ! grep -qx "//go:build sql_driver_${driver}" "internal/fetch/sql/sqldriver_${driver}.go" 2>/dev/null; then
			if [ -f "internal/fetch/sql/sqldriver_${driver}.go" ]; then
				echo "request-type-tags: the sql driver \"${driver}\" is built in with the sql request type and needs no SQL_DRIVERS entry" >&2
			else
				echo "request-type-tags: no sql driver \"${driver}\"" >&2
			fi
			exit 1
		fi
		case ",${tags}," in
		*",sql_driver_${driver},"*) ;;
		*) tags="${tags:+${tags},}sql_driver_${driver}" ;;
		esac
		if [ "$driver" = snowflake ]; then
			case ",${tags}," in
			*",minicore_disabled,"*) ;;
			*) tags="${tags},minicore_disabled" ;;
			esac
		fi
	done
fi
if [ "$optin" = all ]; then
	optin=""
	for type in $(every_type); do
		if grep -qx "//go:build request_type_${type}" "$(typefile "$type")"; then
			optin="${optin:+${optin},}${type}"
		fi
	done
fi
for type in $(printf '%s' "$optin" | tr ',' ' '); do
	if ! grep -qx "//go:build request_type_${type}" "$(typefile "$type")" 2>/dev/null; then
		if grep -qx "//go:build !select_request_types || request_type_${type}" "$(typefile "$type")" 2>/dev/null; then
			echo "request-type-tags: the request type \"${type}\" is in every build and needs no OPT_IN_REQUEST_TYPES entry" >&2
		else
			echo "request-type-tags: no opt-in request type \"${type}\"" >&2
		fi
		exit 1
	fi
	case ",${tags}," in
	*",request_type_${type},"*) ;;
	*) tags="${tags:+${tags},}request_type_${type}" ;;
	esac
done
# A feature is built under the tag of its name, which its file in
# internal/config is built under alone.
for feature in $(printf '%s' "$features" | tr ',' ' '); do
	if ! grep -qx "//go:build ${feature}" "internal/config/$(printf '%s' "$feature" | tr -d _).go" 2>/dev/null; then
		echo "request-type-tags: no opt-in feature \"${feature}\"" >&2
		exit 1
	fi
	case ",${tags}," in
	*",${feature},"*) ;;
	*) tags="${tags:+${tags},}${feature}" ;;
	esac
done
[ -z "$tags" ] || printf '%s\n' "$tags"
