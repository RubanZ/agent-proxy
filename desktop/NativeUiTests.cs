using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

internal static class NativeUiTests
{
    static void Require(bool condition, string message) { if (!condition) throw new InvalidOperationException(message); }
    static async Task Reject(Func<Task> work) { try { await work(); } catch (InvalidOperationException) { return; } throw new Exception("Expected rejection"); }
    public static async Task Run()
    {
        TokenUsageSummaryTests.Run(); KernelPresentationTests.Run();
        var saved = JsonNode.Parse("{\"id\":\"codex\",\"name\":\"Codex\",\"profileID\":\"work\",\"mode\":\"guarded\",\"executable\":\"/fixture/codex\"}")!.AsObject();
        var other = (JsonObject)saved.DeepClone(); other["id"] = "claude";
        var drafts = new RouteDrafts(); var draft = drafts.Value(saved); draft["mode"] = "api"; drafts.Set(draft);
        Require(drafts.Dirty(saved) && !drafts.Dirty(other), "Drafts crossed agents");
        draft["mode"] = "strict"; Require(drafts.Value(saved)["mode"]!.ToString() == "api", "Draft retained caller's mutable object");
        drafts.Cancel("claude"); Require(drafts.Dirty(saved), "Switching lost draft");
        drafts.Cancel("codex"); Require(!drafts.Dirty(saved), "Cancel failed");
        Require(RouteDrafts.Blocks("strict") && RouteDrafts.Blocks("future-mode") && !RouteDrafts.Blocks("api"), "Protection fallback");
        var config = JsonNode.Parse("{\"profiles\":[{\"id\":\"work\",\"name\":\"Работа: длинное название проекта\"}]}")!.AsObject();
        Require(RouteDrafts.Profile(config,"work") == "Работа: длинное название проекта" && RouteDrafts.Profile(config,"missing") == "Не выбран", "Profile label");
        var calls = new List<(string[] Args,string? Input)>();
        var client = new AddonClient((args, input) => {
            calls.Add((args,input));
            return Task.FromResult(args[1] switch { "list" => "[]", "install" or "update" => "{\"id\":\"fixture\",\"digest\":\"reviewed\",\"commit\":\"abc\",\"components\":[]}", "discard" or "remove" or "key" => "", _ => "{\"enabled\":false}" });
        });
        var preview = await client.Preview(" https://git.invalid/helper "," v1 "," plugins/helper ");
        Require(calls[^1].Args.SequenceEqual(new[]{"addon","install","-","--ref=v1","--path=plugins/helper"}) && calls[^1].Input == "https://git.invalid/helper", "URL must use stdin");
        int before = calls.Count; await Reject(()=>client.Confirm(preview,false));
        Require(calls.Count==before,"Unreviewed version confirmed");
        await client.Confirm(preview,true);Require(calls[^1].Args.SequenceEqual(new[]{"addon","confirm","fixture","reviewed"}),"Digest not pinned");
        before=calls.Count;await Reject(()=>client.Enable("fixture",[],null));await Reject(()=>client.Enable("fixture",["agy"],null));await Reject(()=>client.Enable("fixture",["codex"],[]));Require(calls.Count==before,"Empty scope became global");
        await client.Enable("fixture",["claude","codex"],["/project one","/project 'two'"]);
        Require(calls[^1].Args.SequenceEqual(new[]{"addon","enable","fixture","--agent=claude,codex","--project=/project one","--project=/project 'two'"}),"Projects or agents lost");
        await client.SetKey("fixture","FIXTURE_TOKEN","synthetic secret $() ' value");
        Require(calls[^1].Args[^1]=="FIXTURE_TOKEN","Key argument changed");
        Require(calls[^1].Input=="synthetic secret $() ' value"&&!string.Join(' ',calls[^1].Args).Contains("synthetic"),"Key exposed in arguments");
        await client.DeleteKey("fixture","FIXTURE_TOKEN");await client.Discard("fixture");await client.Remove("fixture");
        Require((await client.List()).Count==0,"Empty list");
        var failure=new AddonClient((_,_)=>throw new InvalidOperationException("fixture unavailable"));await Reject(()=>failure.List());
        Console.WriteLine("Native UI: route drafts, labels, consent, exact digest, scopes, stdin, empty mutation replies and errors passed");
    }
}
