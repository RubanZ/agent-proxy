namespace AgentProxy.Desktop;

public sealed class ProfileSavePendingException : InvalidOperationException
{
    public ProfileSavePendingException() : base("Результат сохранения пока неизвестен. Проверьте статус без повторной записи.") { }
}

public sealed class ProfileSaveRejectedException : InvalidOperationException
{
    public ProfileSaveRejectedException(string message) : base(message.Replace("PROFILE_SAVE_REJECTED: ", "").Replace("PROFILE_SAVE_NOT_SENT: ", "")) { }
}
