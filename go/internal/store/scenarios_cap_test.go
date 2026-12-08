package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

// A client must not be able to grow the scenario library without limit.
func TestCreateScenariosStopsAtOwnerCap(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "scenario-cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for batch := 0; batch < MaxScenariosPerOwner/100; batch++ {
		items := make([]ScenarioParams, 0, 100)
		for index := 0; index < 100; index++ {
			items = append(items, ScenarioParams{Body: fmt.Sprintf("Kịch bản %d-%d", batch, index)})
		}
		if _, err := db.CreateScenarios("u_cap", items); err != nil {
			t.Fatalf("seed batch %d: %v", batch, err)
		}
	}
	if _, err := db.CreateScenario("u_cap", ScenarioParams{Body: "Kịch bản vượt hạn mức"}); !errors.Is(err, ErrScenarioLimit) {
		t.Fatalf("err = %v, want ErrScenarioLimit", err)
	}
}
