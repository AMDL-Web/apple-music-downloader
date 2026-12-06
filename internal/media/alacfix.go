package media

import ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"

func repairALACTerminators(song []byte) ([]byte, int, error) {
	return ammp4.RepairALACTerminators(song)
}
