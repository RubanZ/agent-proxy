using Avalonia.Controls;
using Avalonia.Input;
using Avalonia.Interactivity;
using Avalonia.VisualTree;
using System.Text.Json.Nodes;

namespace AgentProxy.Desktop;

// A timer tick must neither take a click away nor touch what a person is doing.
static class BackgroundRefreshSmoke
{
    public static async Task Run(CoreBridge core, MainWindow window, Action<bool, string> require, Func<Func<bool>, Task> wait)
    {
        IEnumerable<Button> Buttons() => window.GetVisualDescendants().OfType<Button>();
        Button Find(string text) => Buttons().First(b => b.Content?.ToString() == text);
        TextBox PathBox() => window.GetVisualDescendants().OfType<TextBox>().First(x => x.PlaceholderText == "Абсолютный путь к исходному CLI");
        bool Shows(string text) => window.GetVisualDescendants().OfType<TextBlock>().Any(x => x.Text?.Contains(text) == true);
        async Task<Task> Tick()
        {
            window.SmokePage(0);
            await wait(() => !window.SmokeTicking);
            var tick = window.SmokeTick();
            require(!tick.IsCompleted, "The background refresh did not start");
            return tick;
        }

        // Typing on another page while the refresh of the overview is still running.
        var tick = await Tick();
        window.SmokePage(1);
        var box = PathBox(); box.Text = "/synthetic/typed"; box.CaretIndex = 4;
        await tick;
        require(PathBox() == box && box.Text == "/synthetic/typed" && box.CaretIndex == 4, "A background refresh redrew the page under the keyboard");
        Find("Отменить изменения").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));

        // Two quick clicks during a refresh save exactly once.
        string path = OperatingSystem.IsWindows() ? @"C:\synthetic\saved.exe" : "/synthetic/saved";
        var before = await core.Json(["status"]);
        tick = await Tick();
        window.SmokePage(1); PathBox().Text = path;
        var save = Find("Сохранить");
        save.RaiseEvent(new RoutedEventArgs(Button.ClickEvent)); save.RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
        await wait(() => Shows("Сохранено для следующего запуска"));
        await tick;
        var after = await core.Json(["status"]);
        require(after["config"]!["agents"]![0]!["executable"]!.ToString() == path, "A click during a refresh was lost");
        require(after["configRevision"]!.GetValue<ulong>() == before["configRevision"]!.GetValue<ulong>() + 1, "A double click saved twice");
        require(Shows("Сохранено для следующего запуска") && PathBox().Text == path, "An old refresh replaced the result of a click");
        await window.SmokeTick(); window.SmokePage(0);
        require(!Shows("Сохранено для следующего запуска"), "The message of an action followed to another page");

        // Answers are applied only while nothing has happened since the question.
        async Task<bool> Applied(Action meanwhile)
        {
            await wait(() => !window.SmokeTicking);
            bool applied = false; var answer = new TaskCompletionSource<Action>();
            var poll = window.Poll(() => answer.Task);
            meanwhile(); answer.SetResult(() => applied = true); await poll;
            return applied;
        }
        window.SmokePage(0);
        require(await Applied(() => { }), "A background answer is never shown");
        require(!await Applied(() => Find("Быстрый запуск").RaiseEvent(new RoutedEventArgs(Button.ClickEvent))), "An answer older than an action was shown");
        window.SmokePage(0);
        var held = Find("Быстрый запуск");
        held.Focus();
        bool redrawn = await Applied(() => held.RaiseEvent(new KeyEventArgs { RoutedEvent = InputElement.KeyDownEvent, Key = Key.Space }));
        require(held.IsPressed, "The button is not held down");
        require(!redrawn, "A redraw would swallow a button held down");

        // Nothing new: the page under the pointer stays as it is.
        window.SmokePage(0); await wait(() => !window.SmokeTicking); await window.SmokeTick();
        held = Find("Быстрый запуск");
        await wait(() => !window.SmokeTicking); await window.SmokeTick();
        require(Find("Быстрый запуск") == held, "An unchanged overview was redrawn");
    }
}
