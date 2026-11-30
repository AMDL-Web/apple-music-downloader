package media

import ammp4 "github.com/AMDL-Web/amcore-go/mp4"

func repairALACTerminators(song []byte) ([]byte, int, error) {
	return ammp4.RepairALACTerminators(song)
}
