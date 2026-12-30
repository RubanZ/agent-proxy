#!/usr/bin/env python3
"""Real form/list/restart and saved-profile VLESS acceptance in isolation.

No Keychain or installed app; no AGENTPROXY_ENGINE_PATH is passed.
--launch-services uses macOS Launch Services like Finder, with a new instance.
"""
import argparse, base64, hashlib, http.client, http.server, json, os, shutil, socket, subprocess, tempfile, threading, time
from pathlib import Path
from urllib.parse import urlsplit
ROOT=Path(__file__).resolve().parents[1]
parser=argparse.ArgumentParser(description=__doc__)
parser.add_argument("--avalonia",action="store_true")
parser.add_argument("--package",type=Path)
parser.add_argument("--launch-services",action="store_true")
args=parser.parse_args()
if not args.avalonia and not args.package: parser.error("pass --package for native SwiftUI")
kind="avalonia" if args.avalonia else "macos"
evidence=ROOT/"build/connection-evidence";evidence.mkdir(exist_ok=True)
temp=Path(tempfile.mkdtemp(prefix="ap-link-smoke-",dir="/private/tmp"))
data=temp/"ap-link-smoke-data"
env={k:v for k,v in os.environ.items() if k in {"PATH","TMPDIR","LANG","LC_ALL","SYSTEMROOT"}}
env.update(AGENTPROXY_DEV_HOME=str(data),AGENTPROXY_LINK_GUI_FIXTURE=str(data),
 AGENTPROXY_DEV_SMOKE="1",AGENTPROXY_DEV_SMOKE_PROFILE="1",AGENTPROXY_DEV_SMOKE_LINK="1",
 AGENTPROXY_DEV_LINK_ACCEPTANCE="1",AGENTPROXY_DEV_ACCEPTANCE_DIR=str(evidence),
 AGENTPROXY_DEV_ACCEPTANCE_ENGINE=str(ROOT/"build/engine/darwin-arm64/sing-box"),
 AGENTPROXY_DEV_CAPTURE_PATH=str(evidence/"macos-package.png"),AGENTPROXY_DEV_CAPTURE_PAGE="proxies",
 DOTNET_ROOT=str(ROOT/"build/dotnet"),DOTNET_CLI_HOME=str(ROOT/"build/dotnet-home"),
 DOTNET_CLI_TELEMETRY_OPTOUT="1",DOTNET_GENERATE_ASPNET_CERTIFICATE="false",DOTNET_SKIP_FIRST_TIME_EXPERIENCE="1")
cli=ROOT/"build/agentproxy"
if args.package: cli=args.package.resolve()/"AgentProxy.app/Contents/Helpers/agentproxy"
env["AGENTPROXY_DEV_CLI"]=str(cli)
rejected=evidence/"avalonia-list-rejected-before-fix.png"
if args.avalonia and rejected.is_file(): env["AGENTPROXY_DEV_REJECTED_SNAPSHOT"]=str(rejected)

class Failure(Exception): pass
def require(value,code):
 if not value: raise Failure(code)
def call(arguments,value=None,expect=True):
 result=subprocess.run([str(cli),"--data-dir",str(data),*arguments],env=env,input=None if value is None else json.dumps(value),capture_output=True,text=True,timeout=20)
 if not expect: return result.returncode!=0
 require(result.returncode==0,"cli-operation")
 return json.loads(result.stdout) if result.stdout.strip() else None
def recv_exact(conn,n):
 data=b""
 while len(data)<n:
  chunk=conn.recv(n-len(data))
  if not chunk: raise EOFError()
  data+=chunk
 return data

direct_hits=[0];engine_hits=[0]
class Direct(http.server.BaseHTTPRequestHandler):
 def do_GET(self):
  direct_hits[0]+=1;self.send_response(200);self.end_headers();self.wfile.write(b"DIRECT")
 def log_message(self,*_): pass
origin=http.server.ThreadingHTTPServer(("127.0.0.1",0),Direct)
threading.Thread(target=origin.serve_forever,daemon=True).start()
target="http://127.0.0.1:"+str(origin.server_port)+"/"
upstream=socket.socket();upstream.bind(("127.0.0.1",0));upstream.listen();upstream.settimeout(.1)
env["AGENTPROXY_DEV_ACCEPTANCE_PORT"]=str(upstream.getsockname()[1])
stopping=threading.Event()
def serve_connection(conn):
 try:
  with conn:
   conn.settimeout(4);header=recv_exact(conn,18)
   require(header[0]==0 and header[1:17]==bytes.fromhex("00112233445566778899aabbccddeeff"),"vless-identity")
   recv_exact(conn,header[17]);request=recv_exact(conn,4);require(request[0]==1,"vless-command")
   lengths={1:4,3:16};n=recv_exact(conn,1)[0] if request[3]==2 else lengths[request[3]];recv_exact(conn,n)
   message=b""
   while b"\r\n\r\n" not in message and len(message)<32768: message+=recv_exact(conn,1)
   engine_hits[0]+=1;body=b"GUI-ENGINE-BYTES";conn.sendall(b"\x00\x00HTTP/1.1 200 OK\r\nContent-Length: "+str(len(body)).encode()+b"\r\nConnection: close\r\n\r\n"+body)
 except (OSError,EOFError,Failure,KeyError): pass
def serve():
 while not stopping.is_set():
  try: conn,_=upstream.accept()
  except socket.timeout: continue
  except OSError: return
  threading.Thread(target=serve_connection,args=(conn,),daemon=True).start()
threading.Thread(target=serve,daemon=True).start()

def route(expect_bytes):
 lease=call(["diagnostic-lease","create","codex"])
 try:
  proxy=urlsplit(lease["url"]);client=http.client.HTTPConnection(proxy.hostname,proxy.port,timeout=12)
  token=base64.b64encode((proxy.username+":"+proxy.password).encode()).decode()
  client.request("GET",target,headers={"Proxy-Authorization":"Basic "+token});response=client.getresponse();body=response.read();client.close()
  require((response.status==200 and body==b"GUI-ENGINE-BYTES") if expect_bytes else response.status==502,"route-result")
 finally: call(["diagnostic-lease","delete"],{"id":lease["id"]})
def bundle_digest():
 if not args.package:
  return {str(p):hashlib.sha256(p.read_bytes()).hexdigest() for p in (cli,ROOT/"desktop/bin/Release/net10.0/AgentProxy.Desktop.dll")}
 app=args.package.resolve()/"AgentProxy.app"
 return {str(p.relative_to(app)):hashlib.sha256(p.read_bytes()).hexdigest() for p in app.rglob("*") if p.is_file()}
def gui(restart=False):
 current=env.copy()
 if restart:
  current["AGENTPROXY_DEV_ACCEPTANCE_RESTART"]="1"
  current.pop("AGENTPROXY_DEV_ACCEPTANCE_ENGINE",None)
 if args.avalonia: command=[str(ROOT/"build/dotnet/dotnet"),str(ROOT/"desktop/bin/Release/net10.0/AgentProxy.Desktop.dll"),"--smoke"]
 elif args.launch_services:
  command=["/usr/bin/open","-n","-W"]
  for key,value in current.items(): command += ["--env",key+"="+value]
  command += [str(args.package.resolve()/"AgentProxy.app"),"--args","--smoke"]
 else: command=[str(args.package.resolve()/"AgentProxy.app/Contents/MacOS/AgentProxy"),"--smoke"]
 result=subprocess.run(command,env=current,capture_output=True,text=True,timeout=100)
 require(result.returncode==0,"gui-exit")
 if args.avalonia:
  values=[]
  for line in result.stdout.splitlines():
   try: value=json.loads(line)
   except ValueError: continue
   if isinstance(value,dict) and "desktopSmoke" in value: values.append(value)
  require(len(values)==1 and values[0].get("desktopSmoke")=="passed","gui-summary")
  require(values[0].get("profileReopen") and values[0].get("listVisible") and values[0].get("engineReady"),"gui-visible-list")
  require(values[0].get("restartVisible" if restart else "formSavedVisible"),"gui-form-or-restart")
  pixels=values[0].get("restartCapture" if restart else "saveCapture",{})
  require(pixels.get("viewportVerified") is True and pixels.get("pixelsVerified") is True,"gui-pixel-and-viewport")
  (evidence/("avalonia-restart.json" if restart else "avalonia-initial.json")).write_text(json.dumps(values[0],indent=2)+"\n")
 else:
  value=json.loads((evidence/"macos-result.json").read_text())
  (evidence/("macos-restart.json" if restart else "macos-initial.json")).write_text(json.dumps(value,indent=2)+"\n")
  require(all(value.get(k) is True for k in ("profileEditorPassed","listVisible","engineReady","windowVisible")) and value.get("profiles")==1,"gui-visible-list")

fixture=subprocess.Popen([str(ROOT/"build/connection-fixture.test"),"-test.run=^TestConnectionGUIFixture$"],env=env,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
report={"platform":"macOS ARM64","gui":kind,"secretBackend":"test-memory-only","enginePathEnvironment":False,"launchServices":args.launch_services}
try:
 for _ in range(100):
  try: call(["status"]);break
  except Failure:
   require(fixture.poll() is None,"fixture-exit");time.sleep(.05)
 else: raise Failure("fixture-timeout")
 require(call(["engine","status"])["state"]=="missing","initial-engine-state")
 bad=temp/"untrusted";bad.write_bytes(b"not an executable")
 require(call(["engine","add"],{"source":str(bad)},False),"untrusted-source-accepted")
 require(call(["engine","status"])["state"]=="missing","bad-source-mutated-engine")
 report["missingAndInvalidSourceRejected"]=True
 original_bundle=bundle_digest();gui();report["realFormVisibleListAndReopen"]=True
 snapshot=call(["status"]);config=snapshot["config"];require(len(config["profiles"])==1 and config["profiles"][0]["name"]=="Synthetic link","saved-profile")
 require(b"00112233-4455-6677-8899-aabbccddeeff" not in (data/"state.json").read_bytes(),"secret-in-state")
 gui(True);report["sameServiceGUIRestart"]=True
 if args.avalonia: report["renderedSnapshotsVerified"]=True
 for agent in config["agents"]: agent["profileID"]=config["profiles"][0]["id"];agent["mode"]="api"
 # The synthetic VLESS destination is loopback. Keep it on the assigned route for this test.
 call(["bypass","set"],{"localhost":False,"privateNetworks":False,"rules":[]})
 call(["config","set"],config);route(True);require(engine_hits[0]>=1 and direct_hits[0]==0,"engine-byte-proof");report["savedGUIProfileVLESSBytes"]=True
 managed=next((data/"engines").rglob("sing-box"));managed.chmod(0o700);managed.write_bytes(b"tampered");managed.chmod(0o500)
 require(call(["engine","status"])["state"]=="invalid","tamper-status")
 require(call(["diagnostic-lease","create","codex"],expect=False),"tampered-engine-launched");require(direct_hits[0]==0,"tamper-fallback")
 call(["engine","add"],{"source":env["AGENTPROXY_DEV_ACCEPTANCE_ENGINE"]});route(True);report["tamperRejectedAndRestored"]=True
 stopping.set();upstream.close();route(False);require(direct_hits[0]==0,"direct-fallback");report["failureClosed"]=True
 report["engineRequests"]=engine_hits[0];report["directRequests"]=direct_hits[0]
 require(original_bundle==bundle_digest(),"signed-bundle-modified")
 if args.package: subprocess.run(["/usr/bin/codesign","--verify","--deep","--strict",str(args.package.resolve()/"AgentProxy.app")],check=True,capture_output=True)
 report["signedBundleUnchanged" if args.package else "applicationFilesUnchanged"]=True;report["passed"]=True
 if args.avalonia:
  shutil.copyfile(evidence/"avalonia-list-after-save.png",evidence/"avalonia-list.png")
  shutil.copyfile(evidence/"avalonia-list-after-save.png",evidence/"avalonia.png")
except Exception as error:
 report.update(passed=False,errorClass=type(error).__name__,failure=str(error) if isinstance(error,Failure) else "harness-error")
finally:
 try: call(["stop"])
 except Exception: pass
 try: fixture.communicate(timeout=10)
 except subprocess.TimeoutExpired: fixture.kill();fixture.communicate()
 stopping.set();upstream.close();origin.shutdown();origin.server_close();shutil.rmtree(temp)
 (evidence/(kind+"-acceptance.json")).write_text(json.dumps(report,indent=2)+"\n")
 (evidence/("macos-package.json" if kind=="macos" else "avalonia.json")).write_text(json.dumps(report,indent=2)+"\n")
 print(json.dumps(report,sort_keys=True))
raise SystemExit(0 if report.get("passed") else 1)
