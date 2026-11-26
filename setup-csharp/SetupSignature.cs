using System.Runtime.InteropServices;
using System.Security.Cryptography;

namespace ForeverXp.Setup;

internal static unsafe partial class SetupSignature
{
    internal static byte[] Signer(string file)
    {
        var verify = new Guid("00AAC56B-CD44-11d0-8CC2-00C04FC295EE");
        fixed (char* name = file)
        {
            var subject = new TrustFile { Size = (uint)sizeof(TrustFile), Path = name };
            var data = new TrustData
            {
                Size = (uint)sizeof(TrustData),
                UiChoice = 2, // WTD_UI_NONE
                SubjectType = 1, // WTD_CHOICE_FILE
                File = &subject,
                StateAction = 1, // WTD_STATEACTION_VERIFY
                Policy = 0x1080, // Cached retrieval and revocation checking for the signer chain.
            };
            try
            {
                if (WinVerifyTrust(-1, &verify, &data) != 0)
                    throw new InvalidDataException("Windows could not verify the Setup Authenticode signature.");
                var provider = WTHelperProvDataFromStateData(data.State);
                var signer = provider == 0 ? 0 : WTHelperGetProvSignerFromChain(provider, 0, 0, 0);
                var certificate = signer == 0 ? null : WTHelperGetProvCertFromChain(signer, 0);
                if (certificate == null || certificate->Context == null ||
                    certificate->Context->Encoded == null || certificate->Context->EncodedSize is 0 or > 65_536)
                    throw new InvalidDataException("Windows did not identify the Setup signing certificate.");
                return SHA256.HashData(new ReadOnlySpan<byte>(certificate->Context->Encoded, (int)certificate->Context->EncodedSize));
            }
            finally
            {
                if (data.State != 0)
                {
                    data.StateAction = 2; // WTD_STATEACTION_CLOSE
                    WinVerifyTrust(-1, &verify, &data);
                }
            }
        }
    }

    [LibraryImport("wintrust.dll")]
    private static partial int WinVerifyTrust(nint window, Guid* action, TrustData* data);

    [LibraryImport("wintrust.dll")]
    private static partial nint WTHelperProvDataFromStateData(nint state);

    [LibraryImport("wintrust.dll")]
    private static partial nint WTHelperGetProvSignerFromChain(nint data, uint index, int counterSigner, uint counterIndex);

    [LibraryImport("wintrust.dll")]
    private static partial ProviderCertificate* WTHelperGetProvCertFromChain(nint signer, uint index);

    [StructLayout(LayoutKind.Sequential)]
    private struct TrustFile
    {
        internal uint Size;
        internal char* Path;
        internal nint File, Subject;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct TrustData
    {
        internal uint Size;
        internal nint PolicyCallback, SipData;
        internal uint UiChoice, RevocationChecks, SubjectType;
        internal TrustFile* File;
        internal uint StateAction;
        internal nint State, Url;
        internal uint Policy, UiContext;
        internal nint SignatureSettings;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct ProviderCertificate
    {
        internal uint Size;
        internal CertificateContext* Context;
    }

    [StructLayout(LayoutKind.Sequential)]
    private struct CertificateContext
    {
        internal uint Encoding;
        internal byte* Encoded;
        internal uint EncodedSize;
    }
}
