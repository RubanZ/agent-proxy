using Avalonia.Controls;
using Avalonia.Interactivity;
using Avalonia.VisualTree;
using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

// Synthetic editor regressions: no protected store writes or provider calls.
static class ProfileCredentialRecoverySmoke
{
    public static async Task Run(CoreBridge core, Window owner)
    {
        foreach (var scenario in new[] { (Exists: false, Update: true), (Exists: false, Update: false), (Exists: true, Update: true) })
        {
            int posts = 0, comparisons = 0;
            JsonObject? saved = null;
            var current = scenario.Exists ? new JsonObject { ["id"] = "synthetic-existing", ["name"] = "Current", ["endpoint"] = "http://127.0.0.1:9" } : null;
            var editor = new ProxyEditor(core, null, draft =>
            {
                posts++;
                if (posts == 1) return Task.FromException(new ProfileSavePendingException());
                saved = (JsonObject)draft.DeepClone();
                return Task.CompletedTask;
            }, () => { comparisons++; return Task.FromResult<ProfileEditorRecovery?>(new ProfileEditorRecovery(42, current, () => { })); });
            var dialog = editor.ShowDialog<JsonObject?>(owner);
            await editor.SmokePaste("http://fixture:fixture-only@127.0.0.1:9", "fixture", "fixture-only", "127.0.0.1");
            var update = editor.GetVisualDescendants().OfType<CheckBox>().Single();
            update.IsChecked = scenario.Update;
            editor.SmokeSave();
            await Wait(() => editor.GetVisualDescendants().OfType<Button>().Any(b => b.Content?.ToString() == "Сверить с AgentProxy" && b.IsVisible));
            Click(editor, "Сверить с AgentProxy");
            await Wait(() => editor.GetVisualDescendants().OfType<Button>().Any(b => b.Content?.ToString() == "Продолжить редактирование с этой версией" && b.IsVisible));
            Require(posts == 1 && comparisons == 1 && !dialog.IsCompleted, "Comparison replayed or confirmed the unknown save");
            Click(editor, "Продолжить редактирование с этой версией");
            bool expected = !scenario.Exists && scenario.Update;
            Require(update.IsChecked == expected, "Recovery changed the explicit authorization choice of an absent profile");
            Require(posts == 1 && !dialog.IsCompleted, "Accepting comparison posted or reported a successful save");
            await editor.SmokeLoaded("fixture", "fixture-only");
            editor.SmokeSave();
            await Wait(() => dialog.IsCompleted);
            Require(posts == 2 && await dialog != null && saved != null, "Deliberate draft save did not complete exactly once");
            Require((saved!["credentials"] != null) == expected, "Credential choice differs from the submitted draft");
            if (expected) Require(saved["credentials"]!["username"]!.ToString() == "fixture" && saved["credentials"]!["password"]!.ToString() == "fixture-only", "Draft credentials lost during recovery");
        }
    }
    static void Click(Control editor, string text) => editor.GetVisualDescendants().OfType<Button>().Single(b => b.Content?.ToString() == text).RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
    static void Require(bool value, string message) { if (!value) throw new InvalidOperationException(message); }
    static async Task Wait(Func<bool> ready) { for (int i = 0; i < 200; i++) { if (ready()) return; await Task.Delay(25); } throw new InvalidOperationException("Credential recovery smoke timed out"); }
}
