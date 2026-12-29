using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;
internal static class KernelPresentationTests
{
    public static void Run()
    {
        using var fixture=typeof(KernelPresentationTests).Assembly.GetManifestResourceStream("kernel-panel-states.json")??throw new InvalidOperationException("Kernel panel fixture missing");
        var rows=JsonNode.Parse(fixture)!.AsArray();
        foreach(var row in rows){var panel=KernelPresentation.From(row!["data"]!.AsObject());if(panel.Status!=row["status"]!.ToString()||panel.Primary!=row["primary"]?.ToString()||panel.Notice!=row["notice"]?.ToString()||panel.ShowIntegrity!=row["integrity"]!.GetValue<bool>())throw new InvalidOperationException("Kernel panel case: "+row["name"]);}
        if(KernelPresentation.From(null).Primary!=null)throw new InvalidOperationException("Unknown state offers install");
    }
}
