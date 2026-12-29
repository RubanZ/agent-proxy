using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

// A read-only comparison; accepting it permits a later, deliberate CAS save.
// A missing receipt never means that the previous write failed.
public sealed record ProfileEditorRecovery(ulong Revision, JsonObject? CurrentProfile, Action Accept);
