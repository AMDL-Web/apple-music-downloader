package playeripc

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOriginNeverSerializesAcrossPlayerIPC(t *testing.T) {
	t.Parallel()
	origin := Origin{Kind: "playlist", ID: "p.1", CatalogID: "pl.2", Version: "v1"}
	rawStart, err := json.Marshal(Start{IDs: []string{"101"}, Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	rawAct, err := json.Marshal(Activity{Kind: "start", ID: "101", Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{string(rawStart), string(rawAct)} {
		if strings.Contains(s, "Origin") || strings.Contains(s, "p.1") || strings.Contains(s, "pl.2") {
			t.Fatalf("origin leaked onto playeripc wire: %s", s)
		}
	}
}
