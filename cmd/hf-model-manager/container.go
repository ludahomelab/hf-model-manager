package main

import (
	"errors"
	"os"
	"strconv"
	"syscall"
	"time"
	_ "time/tzdata" // The scratch image has no system zoneinfo.
)

type identity struct {
	uid, gid, mask int
}

func parseIdentity(uid, gid, mask string) (identity, error) {
	u, ue := strconv.ParseUint(uid, 10, 31)
	g, ge := strconv.ParseUint(gid, 10, 31)
	m, me := strconv.ParseUint(mask, 8, 9)
	if ue != nil || ge != nil || u == 0 || g == 0 {
		return identity{}, errors.New("PUID and PGID must be positive decimal IDs")
	}
	// The owner needs access to the private state and directories it creates.
	if me != nil || len(mask) < 3 || len(mask) > 4 || m&0700 != 0 {
		return identity{}, errors.New("UMASK must be octal 0000–0077, for example 0002")
	}
	return identity{int(u), int(g), int(m)}, nil
}

// Only the container entrypoint uses this path. With CGO disabled the Go
// syscall package applies credential changes to every OS thread. Do this
// before opening either mount, parsing application flags or starting HTTP.
func startContainer() (int, error) {
	id, err := parseIdentity(os.Getenv("PUID"), os.Getenv("PGID"), os.Getenv("UMASK"))
	if err != nil {
		return 0, err
	}
	if os.Geteuid() == 0 {
		if err := syscall.Setgroups(nil); err != nil {
			return 0, err
		}
		if err := syscall.Setgid(id.gid); err != nil {
			return 0, err
		}
		if err := syscall.Setuid(id.uid); err != nil {
			return 0, err
		}
	}
	if os.Getuid() != id.uid || os.Geteuid() != id.uid || os.Getgid() != id.gid || os.Getegid() != id.gid {
		return 0, errors.New("container user must match PUID and PGID")
	}
	syscall.Umask(id.mask)
	zone := os.Getenv("TZ")
	if zone == "" || zone == "Local" {
		return 0, errors.New("set TZ to a time zone name, for example Etc/UTC")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return 0, errors.New("unknown TZ, use an IANA time zone name")
	}
	time.Local = loc
	return id.mask, nil
}
