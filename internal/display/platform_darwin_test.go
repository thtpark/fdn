package display

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/thtpark/fdn/internal/config"
)

func splitHostPortForTest(t *testing.T, addr string) (string, string, error) {
	t.Helper()
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	return h, p, nil
}

// These are pure AX/CF value conversions and the helper's own PID, not display,
// window, permission, screenshot or login probes.
func TestMacAXBridgeUsesSafeOwnedReferencesAndValueBuffers(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	script := `ObjC.import('ApplicationServices'); ObjC.import('Foundation');` + macAXBindings + `
function run() {
  var ownPID = Number($.NSProcessInfo.processInfo.processIdentifier), app = $.AXUIElementCreateApplication(ownPID);
  var array = $.CFArrayCreateMutable(null, 0, null);
  $.CFArrayAppendValue(array, app);
  var arraySlot = Ref('void *'); arraySlot[0] = array;
  if (Number($.CFArrayGetCount(arraySlot[0])) !== 1) throw Error('opaque array slot failed');
  var element = $.CFArrayGetValueAtIndex(arraySlot[0], 0), pid = Ref('int');
  if ($.AXUIElementGetPid(element, pid) !== 0 || Number(pid[0]) !== ownPID) throw Error('owned reference failed');
  var point = $.NSValue.valueWithPoint($.NSMakePoint(1, 2)), size = $.NSValue.valueWithSize($.NSMakeSize(3, 4));
  var pBytes = $.NSMutableData.dataWithLength(16), sBytes = $.NSMutableData.dataWithLength(16);
  point.getValue(pBytes.mutableBytes); size.getValue(sBytes.mutableBytes);
  var p = $.AXValueCreate(1, pBytes.bytes), s = $.AXValueCreate(2, sBytes.bytes);
  var outP = $.NSMutableData.dataWithLength(16), outS = $.NSMutableData.dataWithLength(16);
  if (!$.AXValueGetValue(p, 1, outP.mutableBytes) || !$.AXValueGetValue(s, 2, outS.mutableBytes)) throw Error('value buffer failed');
  var actualP = $.NSValue.valueWithBytesObjCType(outP.bytes, point.objCType).pointValue;
  var actualS = $.NSValue.valueWithBytesObjCType(outS.bytes, size.objCType).sizeValue;
  return JSON.stringify({x:actualP.x, y:actualP.y, width:actualS.width, height:actualS.height});
}`
	data, err := runTool(context.Background(), config.Screen{Display: "macos:1"}, "/usr/bin/osascript", "-l", "JavaScript", "-e", script)
	if err != nil {
		t.Fatal("pure-data native AX bridge failed", err)
	}
	var result struct{ X, Y, Width, Height int }
	if json.Unmarshal(data, &result) != nil || result.X != 1 || result.Y != 2 || result.Width != 3 || result.Height != 4 {
		t.Fatal("AX geometry conversion was not proved")
	}
}

func TestDarwinKernelTCPListeningObservesLoopbackAndWildcardListenersWithoutConnecting(t *testing.T) {
	ctx := context.Background()
	loopback := rfb(t, "RFB 003.889\n")
	_, port, _ := splitHostPortForTest(t, loopback.address)
	ok, err := darwinKernelTCPListening(ctx, "127.0.0.1", port)
	if err != nil || !ok || loopback.accepted.Load() != 0 {
		t.Fatalf("expected passive kernel TCP match on 127.0.0.1:%s, got ok=%v err=%v accepted=%d", port, ok, err, loopback.accepted.Load())
	}
	if wrongHost, err := darwinKernelTCPListening(ctx, "127.0.0.2", port); err != nil || wrongHost {
		t.Fatalf("expected 127.0.0.2:%s not to match 127.0.0.1 listener, got %v %v", port, wrongHost, err)
	}
}

func TestParseMacConsoleUserOwnedHandlesLockedSleepAndRejectsOtherUsers(t *testing.T) {
	lockedConsoleSample := `<dictionary> {
  GID : 20
  Name : macagent
  SessionInfo : <array> {
    0 : <dictionary> {
      kCGSSessionOnConsoleKey : TRUE
      kCGSSessionUserIDKey : 501
      kCGSSessionUserNameKey : macagent
      kCGSessionLoginDoneKey : TRUE
    }
  }
  UID : 501
}`
	if !parseMacConsoleUserOwned([]byte(lockedConsoleSample), 501) {
		t.Fatal("expected locked/asleep session owned by UID 501 to remain recognized")
	}
	if parseMacConsoleUserOwned([]byte(lockedConsoleSample), 502) {
		t.Fatal("other UID was accepted as console owner")
	}
	if parseMacConsoleUserOwned([]byte(lockedConsoleSample), 0) {
		t.Fatal("root UID was accepted as console owner")
	}
	offConsole := `<dictionary> {
  UID : 501
  SessionInfo : <array> {
    0 : <dictionary> {
      kCGSSessionOnConsoleKey : FALSE
      kCGSSessionUserIDKey : 501
      kCGSessionLoginDoneKey : TRUE
    }
  }
}`
	if parseMacConsoleUserOwned([]byte(offConsole), 501) {
		t.Fatal("fast-user-switched background session was accepted as on-console")
	}
	loginWindowOnly := `<dictionary> {
  Name : loginwindow
  UID : 0
}`
	if parseMacConsoleUserOwned([]byte(loginWindowOnly), 501) {
		t.Fatal("logged-out loginwindow was accepted as user session")
	}
}
