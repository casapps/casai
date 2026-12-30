package main

import "github.com/casapps/casai/src/support"

var (
	Version      = "devel"
	CommitID     = "N/A"
	BuildDate    = "N/A"
	BuildEpoch   = "0"
	OfficialSite = ""
)

func init() {
	deriveBuildDate()
}

func deriveBuildDate() {
	support.BuildEpoch = BuildEpoch
	support.DeriveBuildDate()
	BuildDate = support.BuildDate
}
