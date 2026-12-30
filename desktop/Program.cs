using Avalonia;
namespace AgentProxy.Desktop;

internal static class Program
{
    [STAThread] public static void Main(string[] args)
    {
        if (args.Contains("--self-test")) { NativeUiTests.Run().GetAwaiter().GetResult(); return; }
        Build().StartWithClassicDesktopLifetime(args);
    }
    public static AppBuilder Build() => AppBuilder.Configure<App>().UsePlatformDetect();
}
