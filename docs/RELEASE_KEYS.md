# Release imzalama anahtarı (donanım anahtarı)

Proje sahibi kararı (2026-12-23): Cookie Kernel'in testing ve stable release'leri bir **donanım anahtarıyla** imzalanır.

Şu anki anahtar, proje sahibinin Mac'inin **Secure Enclave**'indedir:
- P-256, `p-256-ne` (dışarı aktarılamaz).
- Erişim `bio`: her imza Touch ID ister.
- Özel anahtar çipten hiç çıkmaz. Depoda yalnızca açık anahtar vardır: `keys/cookie-release.pub`.

```text
sk-ecdsa-sha2-nistp256@openssh.com, SHA256:1EZrXvNqmz6szMK/t+Y8by6e4LWTBhZ9QSJMKmhPTaI
sc_auth etiketi: cookie-release (geçerlilik 23.12.2027)
```

FIDO2 güvenlik anahtarları (`ed25519-sk`, `ecdsa-sk`; örneğin YubiKey) da aynı biçimde kabul edilir. İleride yedek anahtar veya rotasyon için kullanılabilirler.

## Nasıl çalışır

- **İmza biçimi:** OpenSSH imzasıdır (PROTOCOL.sshsig), ad alanı `cookie-release`. `manifest.json.sig` bu imzayı tutar; imza `manifest.json`'ın baytlarını kapsar.
- **İmzalama:** `cookie-release pack -key ~/.ssh/cookie-release` çağrısı `ssh-keygen -Y sign`'ı çalıştırır. `~/.ssh/cookie-release` gizli anahtar değil, Secure Enclave'deki anahtarı gösteren bir tutamaçtır. Apple'ın sağlayıcısı (`SSH_SK_PROVIDER=/usr/lib/ssh-keychain.dylib`) imzayı Secure Enclave'e yaptırır; Touch ID ister. İmza yazılmadan önce `.pub` ile doğrulanır.
- **Doğrulama:** `cookie-release verify -pub keys/cookie-release.pub` Go standart kütüphanesiyle yapılır; paketin içindeki hiçbir anahtara güvenilmez.
- **Kanal kuralı:** testing ve stable için iki koşul aranır:
  - anahtar bir güvenlik anahtarı olmalı (`sk-ecdsa-sha2-nistp256@openssh.com` veya `sk-ssh-ed25519@openssh.com`);
  - imzada kullanıcı varlığı bayrağı bulunmalı.
  
  Yazılım anahtarıyla imzalanmış bir testing/stable paketi reddedilir. nightly herhangi bir anahtar kabul eder veya imzasız olabilir.
- **Bayrak notu:** Apple'ın sağlayıcısı imzada `flags=0x21` bildiriyor, yani kullanıcı varlığı set. "Kullanıcı doğrulandı" biti (0x04) set değil. Touch ID şartını imza bayrağı değil, Secure Enclave anahtarının `bio` erişim kuralı uyguluyor.
- **Bağımsız doğrulama:** aynı imzayı OpenSSH de doğrular.

  ```text
  ssh-keygen -Y verify -f allowed_signers -I release -n cookie-release -s manifest.json.sig < manifest.json
  ```

  `-Y verify` dokunma bayrağını denetlemez; bu kuralı `cookie-release verify` uygular.

## Release

testing ve stable paketleri temiz bir çalışma ağacı ve o commit'ten derlenmiş bir imaj ister:

```bash
CHANNEL=testing KEY=~/.ssh/cookie-release SSH_KEYGEN=/usr/bin/ssh-keygen SSH_SK_PROVIDER=/usr/lib/ssh-keychain.dylib ./scripts/release.sh
```

```bash
build/cookie-release verify -pub keys/cookie-release.pub dist/cookie-kernel-<sürüm>-arm64.tar
```

## Kurulum nasıl yapıldı (yeniden kurmak için)

```bash
sc_auth create-ctk-identity -l cookie-release -k p-256-ne -t bio -N "Cookie Kernel release"
```

```bash
mkdir -p ~/.ssh/cookie-release.d && cd ~/.ssh/cookie-release.d && /usr/bin/ssh-keygen -w /usr/lib/ssh-keychain.dylib -K -N ""
```

İkinci komutun ürettiği `id_ecdsa_sk_rk_cookie-release` ve `.pub` dosyaları `~/.ssh/cookie-release` ve `~/.ssh/cookie-release.pub` olarak taşındı. Tutamaç dosyası kaybolursa aynı `-K` komutuyla yeniden alınır; anahtar Secure Enclave'de durur.

## Riskler

- **Mac'e bağlılık:** anahtar yalnızca bu Mac'te bulunur. Mac kaybolur veya sıfırlanırsa anahtar da gider; yedeği yoktur, bu tasarım gereğidir.
- **Bu durumda yapılacak:** yeni bir anahtar üretilir, `keys/cookie-release.pub` değiştirilir ve değişiklik CHANGELOG'da duyurulur. Eski anahtarla imzalanmış paketleri doğrulamak için eski açık anahtar git geçmişinde kalır.
- **Yedek anahtar ve rotasyon:** `verify` şimdilik tek bir güvenilir anahtar kabul ediyor; yedek anahtar ve rotasyon henüz uygulanmadı.
- **Sertifika süresi:** `sc_auth` kimliğinin sertifikası 23.12.2027'de doluyor. Bunun imzalamayı etkileyip etkilemediği denenmedi.

## Test

- Testler hiçbir kalıcı anahtar oluşturmaz.
- `TestSecureEnclaveSignature` ve `TestHardwareSignature`, P-256 ve ed25519 güvenlik anahtarı imza düzenlerini benzetilmiş authenticator'larla üretir. OpenSSH'nin `ssh-keygen -Y verify`'ı ve Cookie'nin doğrulayıcısı bu imzalarda aynı sonuca varır.
- Gerçek Secure Enclave ile uçtan uca imza 2026-12-23'te bu Mac'te doğrulandı: `cookie-release verify` "hardware key, flags=0x21 counter=1" dedi, OpenSSH "Good signature" dedi, tek bayt değiştirilmiş imaj reddedildi.
