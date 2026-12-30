using Avalonia;
using Avalonia.Controls;
using Avalonia.Media.Imaging;
using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

static class DesktopSmoke
{
    public static string Phase = "initialization";
    static string? secretId;
    public static async Task Cleanup(CoreBridge core){if(secretId!=null){try{await core.Call(["secret","delete",secretId]);}catch{}}try{await core.Call(["stop"]);}catch{}}
    public static async Task Run(CoreBridge core, MainWindow window, StackPanel page)
    {
        if (Environment.GetEnvironmentVariable("AGENTPROXY_DEV_SMOKE") != "1") throw new InvalidOperationException();
        await NativeUiTests.Run();
        using var upstream = new TcpListener(IPAddress.Loopback, 0); upstream.Start(); using var stop = new CancellationTokenSource(); int proxyPort = ((IPEndPoint)upstream.LocalEndpoint).Port;
        var serving = Task.Run(async () => { while (!stop.IsCancellationRequested) { try { var socket = await upstream.AcceptTcpClientAsync(stop.Token); _ = Task.Run(async () => { using (socket) { var stream = socket.GetStream(); using var reader = new StreamReader(stream, Encoding.ASCII, false, 1024, true); string? line; do { line = await reader.ReadLineAsync(); } while (!string.IsNullOrEmpty(line)); await stream.WriteAsync(Encoding.ASCII.GetBytes("HTTP/1.1 200 Connection Established\r\n\r\n")); do { line = await reader.ReadLineAsync(); } while (!string.IsNullOrEmpty(line)); await stream.WriteAsync(Encoding.ASCII.GetBytes("HTTP/1.1 200 OK\r\nContent-Length: 9\r\nConnection: close\r\n\r\nvia-proxy")); } }); } catch (OperationCanceledException) { break; } } });
        string id = "smoke-" + Guid.NewGuid().ToString("N");secretId=id;
        Phase="profile-editor";
        var editor = new ProxyEditor(core, null); var dialog = editor.ShowDialog<JsonObject?>(window); await Task.Delay(150);
        Phase="editor-socks5";
        await editor.SmokePaste("socks5://user%2540:pass%40word%3A%25@[::1]:1080", "user%40", "pass@word:%", "::1");
        Phase="editor-https";
        await editor.SmokePaste("https://other%3Auser:p%2Fss@proxy.example:443", "other:user", "p/ss", "proxy.example");
        editor.SmokeServerChange();
        Phase="editor-invalid";
        await editor.SmokeInvalid();Phase="editor-anonymous"; await editor.SmokePaste($"http://127.0.0.1:{proxyPort}", "", "", "127.0.0.1"); await editor.SmokePaste($"http://u%C3%BCser%2540:p%3A%40%252F%F0%9F%94%90@127.0.0.1:{proxyPort}","uüser%40","p:@%2F🔐","127.0.0.1");editor.SmokeSave(); var profile = await dialog ?? throw new InvalidOperationException(); profile["id"] = id;var parsedCredentials=profile["credentials"]!.DeepClone(); profile.Remove("credentials");
        // Discovery now gates launch actions. CI has no user agents installed:
        // provide a known executable only as a detection stand-in. The smoke
        // never clicks Launch; the later Guard probe must fail before execution.
        var snapshot = await core.Json(["status"]); var config = snapshot["config"]!.AsObject(); config["profiles"]!.AsArray().Add(profile.DeepClone()); foreach (var a in config["agents"]!.AsArray()) {
            // Separate files are intentional: discovery deduplicates aliases.
            string detectionCLI = Path.Combine(core.DataDirectory, "standin-" + a!["id"] + (OperatingSystem.IsWindows() ? ".exe" : ""));
            if (OperatingSystem.IsWindows()) File.Copy(Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.System), "cmd.exe"), detectionCLI, true);
            else { File.WriteAllText(detectionCLI, "#!/bin/sh\nexit 0\n"); File.SetUnixFileMode(detectionCLI, UnixFileMode.UserRead | UnixFileMode.UserWrite | UnixFileMode.UserExecute); }
            a["profileID"] = id; a["mode"] = "api"; a["executable"] = detectionCLI;
        }
        await core.Call(["config", "set"], config.ToJsonString());
        Phase="secret-store";
        bool secretRoundtrip = false;
        parsedCredentials["endpoint"]=profile["endpoint"]!.ToString();
        await core.Call(["secret","set",id],parsedCredentials.ToJsonString());
        var loaded=await core.Json(["secret","get",id]);
        secretRoundtrip=loaded["username"]!.ToString()=="uüser%40"&&loaded["password"]!.ToString()=="p:@%2F🔐";
        if(!secretRoundtrip)throw new InvalidOperationException("Stored credentials differ");
        var originalEndpoint=profile["endpoint"]!.ToString();config["profiles"]!.AsArray()[0]!["endpoint"]=originalEndpoint.Replace("127.0.0.1","localhost");
        await core.Call(["config","set"],config.ToJsonString());
        bool wrongServerDenied=false;try{await core.Json(["secret","get",id]);}catch{wrongServerDenied=true;}
        bool wrongSaveDenied=false;try{await core.Call(["secret","set",id],parsedCredentials.ToJsonString());}catch{wrongSaveDenied=true;}
        if(!wrongServerDenied||!wrongSaveDenied)throw new InvalidOperationException("Credential binding failed");
        config["profiles"]!.AsArray()[0]!["endpoint"]=originalEndpoint;await core.Call(["config","set"],config.ToJsonString());

        Phase="profile-reopen";
        var reopened=new ProxyEditor(core,profile);var reopen=reopened.ShowDialog<JsonObject?>(window);
        await reopened.SmokeLoaded("uüser%40","p:@%2F🔐");reopened.SmokeServerChange();reopened.Close(null);await reopen;
        await core.Call(["secret","delete",id]);
        Phase="profile-and-agent-regressions";
        await ProfileAndAgentSmoke.Run(core,window);
        // Exercise actual core broker, not a GUI mock. Keep credentials inside this process.
        Phase="broker-route";
        var lease = await Lease(core, "codex"); try { var uri = new Uri(lease["url"]!.ToString()); var proxy = new WebProxy(new Uri($"http://{uri.Host}:{uri.Port}")) { Credentials = new NetworkCredential("agentproxy", uri.UserInfo.Split(':')[1]) }; using var client = new HttpClient(new HttpClientHandler { UseProxy = true, Proxy = proxy }); client.Timeout = TimeSpan.FromSeconds(5); var body = await client.GetStringAsync("http://never-resolve.invalid/"); if (body != "via-proxy") throw new InvalidOperationException("route failed"); } finally { await Release(core, lease); }
        upstream.Stop(); stop.Cancel(); await serving;
        Phase="broker-failure";
        var failed = await Lease(core, "codex"); try { var uri = new Uri(failed["url"]!.ToString()); using var client = new HttpClient(new HttpClientHandler { Proxy = new WebProxy(new Uri($"http://{uri.Host}:{uri.Port}")) { Credentials = new NetworkCredential("agentproxy", uri.UserInfo.Split(':')[1]) } }); var r = await client.GetAsync("http://never-resolve.invalid/"); if ((int)r.StatusCode != 502) throw new InvalidOperationException("failure fallback"); } finally { await Release(core, failed); }
        Phase="usage";
        string usage = "{\"method\":\"thread/tokenUsage/updated\",\"params\":{\"threadId\":\"synthetic-smoke\",\"tokenUsage\":{\"total\":{\"inputTokens\":17,\"outputTokens\":3}}}}"; await core.Call(["usage", "import", "codex"], usage + "\n" + usage + "\n"); snapshot = await core.Json(["status"]); if (snapshot["usage"]!.AsArray()[0]!["counts"]!["input"]!.GetValue<int>() != 17) throw new InvalidOperationException("dedupe");
        Phase="guard";
        foreach (var a in config["agents"]!.AsArray()) a!["mode"] = "guarded"; await core.Call(["config", "set"], config.ToJsonString()); bool blocked = false; if (!OperatingSystem.IsMacOS()) { try { await core.Call(["run", "codex", "--", "--version"]); } catch { blocked = true; } }
        if (!OperatingSystem.IsMacOS() && !blocked) throw new InvalidOperationException("guard fallback");
        Phase="window";
        await window.SmokeRefresh();
        window.SmokePage(0);if(!OperatingSystem.IsMacOS()&&!window.SmokeLaunchBlocked())throw new InvalidOperationException("Guard launch controls enabled");
        for (int i = 0; i < 5; i++) { window.SmokePage(i); await Task.Delay(100); }
        window.SmokePage(0); await Task.Delay(200);
        var capture = Environment.GetEnvironmentVariable("AGENTPROXY_DEV_SCREENSHOT"); if (capture != null) { using var bitmap = new RenderTargetBitmap(new PixelSize((int)window.Bounds.Width, (int)window.Bounds.Height)); bitmap.Render(window); using var png = File.Create(capture); bitmap.Save(png,PngBitmapEncoderOptions.Default); }
        await core.Call(["stop"]);
        Console.WriteLine(System.Text.Json.JsonSerializer.Serialize(new { desktopSmoke = "passed", nativeWindow = window.IsVisible, pages = 5, profileEditor = true, profileReopen = true, percentDecodeOnce = true, serverBinding=true, proxyRouting = true, failureClosed = true, usageDedupe = true, guardBlocked = blocked, secretRoundtrip, platform = System.Runtime.InteropServices.RuntimeInformation.OSDescription }));
    }
    static async Task<JsonObject> Lease(CoreBridge core, string agent)
    { // Use CLI test command with user-only IPC.
        return await core.Json(["diagnostic-lease", "create", agent]);
    }
    static async Task Release(CoreBridge core, JsonObject lease) => await core.Call(["diagnostic-lease", "delete"], new JsonObject { ["id"] = lease["id"]!.ToString() }.ToJsonString());
}
