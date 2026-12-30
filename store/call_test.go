package store_test

import (
	"database/sql"
	"testing"
	"time"

	oct "github.com/sdf1979/onectech-common"
	"github.com/sdf1979/onectech-common/aggregator"
)

func TestCallReportFromDatabase(t *testing.T) {
	t.Chdir(t.TempDir())
	analysis := oct.NewAnalysis()
	analysis.SetKeepDB(true)
	records := []string{
		"00:00.000001-10,CALL,1,process=rphost,p:processName=ib,Context=direct,CpuTime=3,MemoryPeak=7",
		"00:00.000002-20,CALL,1,process=rphost,p:processName=ib,Context=direct,CpuTime=5,MemoryPeak=9",
		"00:00.000002-0,CONTEXT,1,Context=ignored",
		"00:00.000003-30,CALL,1,process=rphost,p:processName=ib,OSThread=1,t:connectID=2,SessionID=3,Usr=u",
		"00:00.000004-0,CONTEXT,1,OSThread=1,t:connectID=2,SessionID=4,Context=other",
		"00:00.000004-0,CONTEXT,1,OSThread=1,t:connectID=4,SessionID=3,Context=other",
		"00:00.000004-0,CONTEXT,1,OSThread=4,t:connectID=2,SessionID=3,Context=other",
		"00:00.000005-40,CALL,1,process=rphost,p:processName=ib,OSThread=1,t:connectID=2,SessionID=3,Func=F,Module=M,Method=N",
		"00:00.000005-0,CONTEXT,1,OSThread=1,t:connectID=2,SessionID=3,Context='old context'",
		"00:00.000006-0,Context,1,OSThread=1,t:connectID=2,SessionID=3,Context=unused",
		"00:00.000007-50,CALL,1,process=rmngr,p:processName=ib,Func=F,Module=M,Method=N",
		"00:00.000009-0,CONTEXT,1,OSThread=9,Context=fromDatabase",
		"00:00.000008-60,CALL,1,process=rphost,p:processName=ib,OSThread=9",
	}
	events := make(chan *oct.EventLog, len(records))
	for _, record := range records {
		events <- oct.NewEvent(time.Unix(0, 0), []byte(record+"\n"))
	}
	close(events)
	analysis.Process(events)

	check := func(root *oct.Node) {
		t.Helper()
		want := map[string]int64{"direct": 30, "old context": 40, "F.M.N": 50, "fromDatabase": 60}
		root.Walk(func(node *oct.Node, depth int) {
			counter := node.Agg().(*aggregator.CallCounter)
			if depth == 0 && counter.Count != 5 {
				t.Errorf("total calls: got %d, want 5", counter.Count)
			}
			if depth != 2 {
				return
			}
			key := node.Key()
			if duration, ok := want[key]; !ok || int64(counter.Duration) != duration {
				t.Errorf("context %q: unexpected duration %d", key, counter.Duration)
			}
			if key == "direct" && (counter.Count != 2 || counter.CpuTime != 8 || counter.MemoryPeak != 16) {
				t.Errorf("direct: unexpected counters %+v", counter)
			}
			delete(want, key)
		})
		if len(want) != 0 {
			t.Errorf("missing contexts: %v", want)
		}
	}
	check(analysis.Call())
	check(oct.NewAnalysisDB().Call())

	db, err := sql.Open("sqlite", "tmp.db")
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("DROP TABLE calls; DROP TABLE contexts")
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if count := oct.NewAnalysisDB().Call().Agg().(*aggregator.CallCounter).Count; count != 0 {
		t.Errorf("legacy database: got %d calls, want 0", count)
	}
}
