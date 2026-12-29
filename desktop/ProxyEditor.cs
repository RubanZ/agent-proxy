using Avalonia;
using Avalonia.Controls;
using Avalonia.Layout;
using System.Text.Json.Nodes;
using Avalonia.Interactivity;
namespace AgentProxy.Desktop;

public sealed class ProxyEditor : Window
{
    readonly Func<JsonObject,Task>? persist;
    bool pending;
    readonly Func<Task<ProfileEditorRecovery?>>? reconcile;
    readonly Button recoverButton=new(){Content="Сверить с AgentProxy"};
    readonly Button acceptRecovery=new(){Content="Продолжить редактирование с этой версией",IsVisible=false};
    readonly TextBlock comparison=new(){TextWrapping=Avalonia.Media.TextWrapping.Wrap};
    ProfileEditorRecovery? recovery;
    readonly TextBox options = new() { PlaceholderText = "Параметры TLS и транспорта после ?", PasswordChar = '●' };
    readonly CoreBridge core; readonly string id; readonly TextBox name = new() { PlaceholderText = "Название профиля" }, paste = new() { PlaceholderText = "Вставьте полную ссылку прокси" }, host = new() { PlaceholderText = "Сервер / IPv6 без скобок" }, port = new() { PlaceholderText = "Порт" }, user = new() { PlaceholderText = "Логин / UUID / метод SS", PasswordChar = '●' }, password = new() { PlaceholderText = "Пароль", PasswordChar = '●' }; readonly ComboBox scheme = new() { ItemsSource = new[] { "http", "https", "socks5", "vless", "trojan", "ss", "vmess", "hysteria2", "tuic" }, SelectedIndex = 0 }; readonly CheckBox update = new() { Content = "Обновить учётные данные (пустые — удалить авторизацию)" }; readonly TextBlock error = new() { TextWrapping = Avalonia.Media.TextWrapping.Wrap }; bool applying; bool parsing;bool saving; bool invalidPaste; int revision; Button? saveButton;
    public ProxyEditor(CoreBridge core, JsonObject? profile, Func<JsonObject,Task>? persist = null, Func<Task<ProfileEditorRecovery?>>? reconcile = null, bool resumePending = false)
    {
        this.core = core; this.persist=persist; this.reconcile=reconcile; pending=resumePending; id = profile?["id"]!.ToString() ?? Guid.NewGuid().ToString(); Title = "Прокси-профиль"; Width = 560; Height = 760; MinWidth = 480; WindowStartupLocation = WindowStartupLocation.CenterOwner;
        Closing+=(_,e)=>{if(saving)e.Cancel=true;};
        foreach(var entry in new (Control control,string label)[]{(name,"Название профиля"),(paste,"Ссылка прокси для разбора"),(scheme,"Схема прокси"),(host,"Сервер прокси"),(port,"Порт прокси"),(user,"Логин прокси"),(password,"Пароль прокси")})Avalonia.Automation.AutomationProperties.SetName(entry.control,entry.label);
        var fields = new StackPanel { Margin = new Thickness(24), Spacing = 12 }; void Label(string s) => fields.Children.Add(new TextBlock { Text = s }); Label("Название"); fields.Children.Add(name); Label("Ссылка — реквизиты автоматически уйдут в отдельные поля"); fields.Children.Add(paste); Label("Схема"); fields.Children.Add(scheme); Label("Сервер"); fields.Children.Add(host); Label("Порт"); fields.Children.Add(port); Label("Логин"); fields.Children.Add(user); Label("Пароль"); fields.Children.Add(password); Label("Параметры TLS / транспорта (защищённое хранилище)"); fields.Children.Add(options); fields.Children.Add(new TextBlock { Text = "VLESS TCP/TLS/REALITY, WS, gRPC. XHTTP и подписки не поддерживаются. Для новых схем требуется проверенный sing-box.", TextWrapping = Avalonia.Media.TextWrapping.Wrap }); fields.Children.Add(update); fields.Children.Add(error);fields.Children.Add(recoverButton);fields.Children.Add(comparison);fields.Children.Add(acceptRecovery);recoverButton.IsVisible=pending;
        recoverButton.Click+=async(_,_)=>{
            if(saving||this.reconcile==null)return;
            recovery=null;acceptRecovery.IsVisible=false;comparison.Text="";
            saving=true;fields.IsEnabled=false;
            try{recovery=await this.reconcile();if(recovery==null){pending=false;saving=false;password.Text="";Close(new JsonObject{["id"]=id,["name"]=name.Text,["endpoint"]=Endpoint()});return;}
                var current=recovery.CurrentProfile;comparison.Text="Исход прошлой записи неизвестен. Сейчас в ядре: "+(current==null?"профиль отсутствует":current["name"]+" · "+current["endpoint"])+". Черновик сохранён. Это не подтверждение сохранения.";acceptRecovery.IsVisible=true;
            }catch(ProfileSaveRejectedException e){pending=false;recoverButton.IsVisible=false;saveButton!.Content="Сохранить";SetDraftEnabled(true);error.Text=e.Message;}catch(Exception e){if(e is ProfileSavePendingException)error.Text=e.Message;else error.Text="Не удалось сверить состояние. Черновик сохранён; запустите ядро и повторите сверку.";}
            finally{saving=false;fields.IsEnabled=true;}
        };
        acceptRecovery.Click+=(_,_)=>{
            try{
                var accepted=recovery!;accepted.Accept();
                pending=false;recovery=null;acceptRecovery.IsVisible=false;recoverButton.IsVisible=false;
                // Keep the explicit choice when there is no stored profile;
                // overwriting an existing secret still requires fresh opt-in.
                if(accepted.CurrentProfile!=null)update.IsChecked=false;
                comparison.Text=accepted.CurrentProfile==null
                    ?"Выбор авторизации черновика сохранён. Проверьте поля и сохраните профиль."
                    :"Реквизиты черновика сохранены в полях. Для их записи снова включите обновление.";
                saveButton!.Content="Сохранить";SetDraftEnabled(true);error.Text="";
            }catch{error.Text="Состояние изменилось. Сверьте его с AgentProxy ещё раз.";}
        };
        var save = new Button { Content = "Сохранить" }; saveButton = save; var cancel = new Button { Content = "Отмена" }; cancel.Click += (_, _) => Close(null); save.Click += async (_, _) => await Save(fields); fields.Children.Add(new StackPanel { Orientation = Orientation.Horizontal, Spacing = 12, Children = { cancel, save } }); Content = new ScrollViewer { Content = fields };
        Observe(paste, async () => { if (applying || string.IsNullOrEmpty(paste.Text)) return; string input = paste.Text; applying = true; paste.Text = ""; applying = false; int current = ++revision; ClearCredentials(); parsing = true; invalidPaste = false; saveButton!.IsEnabled = false; try { var parsed = await core.Json(["proxy-parse"], input); if (current != revision) return; Apply(parsed); error.Text = ""; } catch { if (current != revision) return; ClearCredentials(); invalidPaste = true; error.Text = "Неверная ссылка или неподдерживаемые параметры. XHTTP, небезопасный TLS и подписки не поддерживаются."; } finally { if (current == revision) { parsing = false; saveButton!.IsEnabled = !invalidPaste; } } });
        Observe(host, ServerChanged); Observe(port,ServerChanged); scheme.PropertyChanged += (_,e)=>{if(e.Property==ComboBox.SelectedIndexProperty)ServerChanged();}; Observe(user,CredentialsChanged);Observe(password,CredentialsChanged);Observe(options,CredentialsChanged);
        Opened += async (_, _) => { if(resumePending){SetDraftEnabled(false);saveButton!.Content="Проверить результат";} if (profile == null) return; name.Text = profile["name"]!.ToString(); int current = revision; try { var parsed = await core.Json(["proxy-parse"], profile["endpoint"]!.ToString()); if (current != revision) return; Apply(parsed); update.IsChecked = false; if(resumePending){applying=true;user.Text=profile["credentials"]?["username"]?.ToString()??"";password.Text=profile["credentials"]?["password"]?.ToString()??"";options.Text=profile["credentials"]?["options"]?.ToString()??"";update.IsChecked=profile["credentials"]!=null;applying=false;return;} try { var secret = await core.Json(["secret", "get", id]); if (current != revision) return; applying = true; user.Text = secret["username"]?.ToString() ?? ""; password.Text = secret["password"]?.ToString() ?? ""; options.Text = secret["options"]?.ToString() ?? ""; applying = false; } catch { if (current == revision) error.Text = "Сохранённые реквизиты недоступны или привязаны к другому адресу. Введите заново при необходимости."; } } catch { error.Text = "Не удалось открыть профиль"; } };
    }
    async Task Save(StackPanel fields)
    {
        if(parsing||invalidPaste||saving)return;
        saving=true;fields.IsEnabled=false;
        string draftEndpoint=Endpoint(),draftUser=user.Text??"",draftPassword=password.Text??"",draftName=name.Text??"",draftOptions=options.Text??"";
        bool draftUpdate=update.IsChecked==true;int current=revision;
        JsonObject result;
        try
        {
            var parsed=await core.Json(["proxy-parse"],draftEndpoint);
            if(current!=revision){saving=false;fields.IsEnabled=true;return;}
            if(string.IsNullOrWhiteSpace(draftName))throw new InvalidOperationException();
            result=new JsonObject{["id"]=id,["name"]=draftName,["endpoint"]=parsed["endpoint"]!.ToString()};
            if(draftUpdate)result["credentials"]=new JsonObject{["username"]=draftUser,["password"]=draftPassword,["options"]=draftOptions};
            if(draftUpdate)await core.Json(["proxy-validate"],new JsonObject{["endpoint"]=parsed["endpoint"]!.ToString(),["credentials"]=result["credentials"]!.DeepClone()}.ToJsonString());
        }
        catch { error.Text="Проверьте название, адрес и порт. Секреты не сохранены.";saving=false;fields.IsEnabled=true;return; }
        try
        {
            if(persist!=null)await persist(result);
            password.Text="";
            saving=false;Close(result);
        }
        catch(ProfileSavePendingException e)
        {
            pending=true;recoverButton.IsVisible=true;error.Text=e.Message;saveButton!.Content="Проверить результат";
        }
        catch
        {
            pending=false;recoverButton.IsVisible=false;saveButton!.Content="Сохранить";
            error.Text="Не удалось сохранить профиль и реквизиты. Черновик сохранён — повторите попытку. Если настройки изменены в другом окне, отмените и откройте профиль заново.";
        }
        finally { saving=false;fields.IsEnabled=true;SetDraftEnabled(!pending); }
    }
    void SetDraftEnabled(bool enabled){foreach(var control in new Control[]{name,paste,host,port,user,password,options,scheme,update})control.IsEnabled=enabled;}
    static void Observe(TextBox box,Action change){box.PropertyChanged+=(_,e)=>{if(e.Property==TextBox.TextProperty)change();};}
    string Endpoint() { string h = host.Text ?? ""; if (h.Contains(':') && !h.StartsWith('[')) h = "[" + h + "]"; return $"{scheme.SelectedItem}://{h}:{port.Text}"; }
    void ClearCredentials() { applying = true; user.Text = ""; password.Text = ""; options.Text = ""; update.IsChecked = true; applying = false; }
    void CredentialsChanged(){if(applying)return;revision++;parsing=false;invalidPaste=false;update.IsChecked=true;error.Text="";if(saveButton!=null)saveButton.IsEnabled=true;}
    void ServerChanged() { if (applying) return; revision++; parsing = false; invalidPaste = false; if (saveButton != null) saveButton.IsEnabled = true; error.Text = ""; ClearCredentials(); }
    void Apply(JsonObject p) { applying = true; scheme.SelectedItem = p["scheme"]!.ToString(); options.Text = p["options"]?.ToString() ?? ""; host.Text = p["host"]!.ToString(); port.Text = p["port"]!.ToString(); user.Text = p["username"]!.ToString(); password.Text = p["password"]!.ToString(); update.IsChecked = true; applying = false; }
    public async Task SmokePaste(string link, string expectedUser, string expectedPassword, string expectedHost) { paste.Text = link; for (int i = 0; i < 100; i++) { await Task.Delay(40); if (!parsing && host.Text == expectedHost && user.Text == expectedUser && password.Text == expectedPassword) return; } throw new InvalidOperationException("Editor parsing failed"); }
    public async Task SmokeInvalid() { paste.Text = "socks5://sensitive:bad@localhost:99999"; for(int i=0;i<100 && parsing;i++)await Task.Delay(40); if (!invalidPaste || saveButton!.IsEnabled || user.Text != "" || password.Text != "" || (error.Text?.Contains("sensitive") ?? false)) throw new InvalidOperationException("Invalid input retained credentials"); }
    public void SmokeSave() { name.Text = "Synthetic profile"; saveButton!.RaiseEvent(new RoutedEventArgs(Button.ClickEvent)); }
    public void AcceptanceSave() { name.Text = "Synthetic link"; saveButton!.RaiseEvent(new RoutedEventArgs(Button.ClickEvent)); }
    public void AcceptanceName() { name.Text = "Synthetic link"; }

    public async Task SmokeLoaded(string expectedUser,string expectedPassword){for(int i=0;i<100;i++){await Task.Delay(40);if(user.Text==expectedUser&&password.Text==expectedPassword)return;}throw new InvalidOperationException("Reopened credentials differ");}
    public void SmokeOptions(string expected){if(options.Text!=expected)throw new InvalidOperationException("Reopened connection options differ");}
    public void SmokeServerChange(){host.Text="changed.example";if(user.Text!=""||password.Text!="")throw new InvalidOperationException("Credentials moved to another host");}

}
