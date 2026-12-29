#!/usr/bin/env python3
"""Build native desktop package on its own OS. Never publish a GitHub Release."""
import hashlib,json,os,platform,re,shutil,subprocess,sys,tarfile,zipfile
from pathlib import Path
from package_docs import stage_docs
ROOT=Path(__file__).resolve().parents[2]
os.chdir(ROOT)
def run(*args,**kw): return subprocess.run(list(args),check=True,**kw)
version=os.environ.get("BUILD_VERSION",(ROOT/"VERSION").read_text().strip())
if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?",version):raise SystemExit("Invalid version")
if os.environ.get("GITHUB_REF_TYPE")=="tag" and os.environ.get("GITHUB_REF_NAME")!="v"+version:raise SystemExit("Tag must match VERSION")
system=platform.system();label={"Darwin":"macos","Windows":"windows","Linux":"linux"}[system];arch="universal" if system=="Darwin" else "arm64" if platform.machine().lower() in ("arm64","aarch64") else "x64"
output=ROOT/"build/packages";output.mkdir(parents=True,exist_ok=True)
folder=ROOT/"build/stage"/f"AgentProxy-{version}-{label}-{arch}";
if folder.exists():shutil.rmtree(folder)
folder.mkdir(parents=True,exist_ok=True)
cli_flags=f"-X main.version={version} -X main.displayName=AgentProxy"
cli=ROOT/"build"/("agentproxy.exe" if system=="Windows" else "agentproxy")
run("go","build","-C","core","-trimpath","-ldflags",cli_flags,"-o",str(cli),"./cmd/agentproxy-dev")
if system=="Darwin":
 app=folder/"AgentProxy.app"; (app/"Contents/MacOS").mkdir(parents=True);(app/"Contents/Helpers").mkdir()
 slices=[]
 for goarch,swiftarch in [("arm64","arm64"),("amd64","x86_64")]:
  env=os.environ.copy();env.update(GOARCH=goarch,CGO_ENABLED="1",CC="clang",CGO_CFLAGS="-arch "+swiftarch+" -mmacosx-version-min=14.0",CGO_LDFLAGS="-arch "+swiftarch+" -mmacosx-version-min=14.0")
  helper=ROOT/"build"/("agentproxy-"+goarch)
  run("go","build","-C","core","-trimpath","-ldflags",cli_flags,"-o",str(helper),"./cmd/agentproxy-dev",env=env)
  scratch="build/swift-"+swiftarch
  swift_env=os.environ.copy();swift_env["MACOSX_DEPLOYMENT_TARGET"]="14.0"
  run("swift","build","--package-path","macos","-c","release","--arch",swiftarch,"-Xswiftc","-file-prefix-map","-Xswiftc",str(ROOT)+"=/AgentProxy","--disable-sandbox","--scratch-path",scratch,"--cache-path","build/spm-cache","--config-path","build/spm-config","--security-path","build/spm-security",env=swift_env)
  slices.append((ROOT/scratch/"release/AgentProxy",helper))
 run("lipo","-create",*[str(s[0]) for s in slices],"-output",str(app/"Contents/MacOS/AgentProxy"))
 run("lipo","-create",*[str(s[1]) for s in slices],"-output",str(app/"Contents/Helpers/agentproxy"))
 run("xcrun","strip","-S",str(app/"Contents/MacOS/AgentProxy"))
 for binary in [app/"Contents/MacOS/AgentProxy",app/"Contents/Helpers/agentproxy"]:
  found=subprocess.check_output(["lipo","-archs",str(binary)],text=True).split()
  if set(found)!={"arm64","x86_64"}:raise SystemExit("Universal architecture verification failed")
 import plistlib
 (app/"Contents/Resources").mkdir()
 shutil.copy2(ROOT/"macos/Resources/AppIcon.icns",app/"Contents/Resources/AppIcon.icns")
 info=plistlib.loads((ROOT/"macos/Info.plist").read_bytes());info["CFBundleName"]="AgentProxy";info["CFBundleDisplayName"]="AgentProxy";info["CFBundleIconFile"]="AppIcon.icns";info["CFBundleShortVersionString"]=version;info["CFBundleVersion"]=version;(app/"Contents/Info.plist").write_bytes(plistlib.dumps(info))
 run("codesign","--force","--sign","-","--identifier","dev.agentproxy.cli",str(app/"Contents/Helpers/agentproxy"));run("codesign","--force","--sign","-","--identifier","dev.agentproxy.macos",str(app));run("codesign","--verify","--deep","--strict",str(app))
else:
 run("dotnet","restore","desktop","--locked-mode")
 run("dotnet","publish","desktop","-c","Release","-r",f"{'win' if system=='Windows' else 'linux'}-{arch}","--self-contained","true","-p:RestoreLockedMode=true","-p:DebugType=None","-p:DebugSymbols=false","-p:Version="+version,"-o",str(folder))
 shutil.copy2(cli,folder/cli.name)
 # Native vendor PDBs are debug artifacts, not runtime dependencies.
 for symbols in folder.rglob("*.pdb"):symbols.unlink()
 if system=="Linux":
  (folder/"agentproxy.desktop").write_text('[Desktop Entry]\nType=Application\nName=AgentProxy\nExec=AgentProxy.Desktop\nTerminal=false\nCategories=Network;Utility;\n')
required=(["AgentProxy.app/Contents/MacOS/AgentProxy","AgentProxy.app/Contents/Helpers/agentproxy"] if system=="Darwin" else ["AgentProxy.Desktop.exe" if system=="Windows" else "AgentProxy.Desktop",cli.name])
for name in required:
 if not (folder/name).is_file() or (folder/name).stat().st_size==0:raise SystemExit("Native executable missing")
 if str(ROOT).encode() in (folder/name).read_bytes():raise SystemExit("Build machine path leaked into executable")
shutil.copy2(ROOT/"VERSION",folder/"VERSION")
# The README, its pictures and the local documents it links to, by exact list.
stage_docs(ROOT,folder)
# The GPL engine stays an optional, separately obtained program. Packages carry
# the reviewed provisioner and setup instructions, never an ambient executable.
(folder/"scripts").mkdir(exist_ok=True)
for name in ("provision-engine.py","engine-lock.json"):shutil.copy2(ROOT/"scripts"/name,folder/"scripts"/name)
manifest={"version":version,"os":label,"arch":arch,"signature":"ad-hoc; not notarized" if system=="Darwin" else "unsigned","files":{p.relative_to(folder).as_posix():hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(folder.rglob('*')) if p.is_file()}}
(folder/"manifest.json").write_text(json.dumps(manifest,indent=2))
# Validate the actual payload, refusing runtime data or credentials in delivered packages.
for p in folder.rglob('*'):
 if p.is_symlink() and not p.resolve().is_relative_to(folder.resolve()):raise SystemExit("External package symlink")
 if p.name in ("state.json","auth.json","credentials.json","core.sock","core.lock") or p.suffix in (".dpapi",".command",".pdb"):raise SystemExit("Forbidden package entry")
for file,digest in manifest["files"].items():
 if hashlib.sha256((folder/file).read_bytes()).hexdigest()!=digest:raise SystemExit("Content checksum mismatch")
if system=="Linux":
 archive=output/(folder.name+".tar.gz")
 def neutral(info):info.uid=0;info.gid=0;info.uname="";info.gname="";return info
 with tarfile.open(archive,"w:gz") as tar:tar.add(folder,arcname=folder.name,filter=neutral)
elif system=="Darwin":
 archive=output/(folder.name+".zip");run("ditto","-c","-k","--sequesterRsrc","--keepParent",str(folder),str(archive))
else:
 archive=output/(folder.name+".zip")
 with zipfile.ZipFile(archive,"w",zipfile.ZIP_DEFLATED) as z:
  for p in folder.rglob('*'):
   if p.is_file():z.write(p,p.relative_to(folder.parent))
(output/(archive.name+".sha256")).write_text(hashlib.sha256(archive.read_bytes()).hexdigest()+"  "+archive.name+"\n")
print(json.dumps({"package":archive.name,"version":version,"platform":label,"signature":manifest["signature"],"files":len(manifest["files"])}))
