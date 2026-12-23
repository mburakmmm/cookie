# Release imzalama anahtarı (donanım anahtarı)

Proje sahibi kararı (2026-12-23): Cookie Kernel'in testing ve stable release'leri bir **FIDO2 donanım anahtarıyla** imzalanır (ör. YubiKey 5, ed25519 destekli FIDO2 anahtarları).

- Özel anahtar cihazın dışına hiç çıkmaz.
- Her imza fiziksel dokunma ister. `verify-required` ile PIN de ister.
- Depoya yalnızca **açık anahtar** girer.

## Nasıl çalışır

- **İmza biçimi:** OpenSSH imzasıdır (PROTOCOL.sshsig), ad alanı `cookie-release`. `manifest.json.sig` bu imzayı tutar; imza `manifest.json`'ın baytlarını kapsar.
- **İmzalama:** `cookie-release pack -key <dosya>` çağrısı `ssh-keygen -Y sign`'ı çalıştırır. FIDO2 anahtarında `<dosya>` gizli anahtar değil, yalnızca cihazdaki anahtarı gösteren bir tutamaçtır. İmza yazılmadan önce `<dosya>.pub` ile doğrulanır.
- **Doğrulama:** `cookie-release verify -pub keys/cookie-release.pub` Go standart kütüphanesiyle yapılır; paketin içindeki hiçbir anahtara güvenilmez.
- **Kanal kuralı:** testing ve stable için iki koşul aranır:
  - anahtar türü `sk-ssh-ed25519@openssh.com` olmalı;
  - imzada kullanıcı varlığı (dokunma) bayrağı bulunmalı.
  
  Yazılım anahtarıyla imzalanmış bir testing/stable paketi reddedilir. nightly herhangi bir ed25519 anahtarı kabul eder veya imzasız olabilir.
- **Bağımsız doğrulama:** aynı imzayı OpenSSH'nin kendisi de doğrulayabilir.

  ```text
  ssh-keygen -Y verify -f allowed_signers -I release -n cookie-release -s manifest.json.sig < manifest.json
  ```

  Not: `ssh-keygen -Y verify` dokunma bayrağını denetlemez; bu kuralı `cookie-release verify` uygular.

## Kurulum (bir kez, proje sahibi yapar)

1. **FIDO2 destekli ssh-keygen.** macOS'un `/usr/bin/ssh-keygen`'ı FIDO2 anahtarlarını kendi başına desteklemeyebilir ("No FIDO SecurityKeyProvider" hatası). Bu durumda Homebrew OpenSSH'yi kullan:

   ```bash
   brew install openssh
   ```

   Sonra `SSH_KEYGEN=/opt/homebrew/bin/ssh-keygen` ver.
2. **Anahtarı cihazda oluştur.** Cihaz dokunma ve PIN isteyecek:

   ```bash
   /opt/homebrew/bin/ssh-keygen -t ed25519-sk -O resident -O verify-required -O application=ssh:cookie-release -C cookie-release -f ~/.ssh/cookie-release
   ```

   - `-O resident`, tutamaç kaybolsa bile `ssh-keygen -K` ile cihazdan geri alınabilsin diye.
   - `~/.ssh/cookie-release` dosyası depo dışındadır; `cookie-release` depo içindeki bir anahtar yolunu reddeder.
3. **Açık anahtarı depoya koy.** Gizli bir şey içermez; commit edilebilir:

   ```bash
   mkdir -p keys && cp ~/.ssh/cookie-release.pub keys/cookie-release.pub
   ```

4. **Yedek.** İkinci bir donanım anahtarı önerilir. Şu an `verify` tek bir güvenilir anahtar kabul ediyor; yedek anahtar ve anahtar rotasyonu henüz uygulanmadı (bkz. `docs/m08/REPORT.md`).

## Release

```bash
CHANNEL=testing KEY=~/.ssh/cookie-release SSH_KEYGEN=/opt/homebrew/bin/ssh-keygen ./scripts/release.sh
```

```bash
build/cookie-release verify -pub keys/cookie-release.pub dist/cookie-kernel-0.1.0-arm64.tar
```

## Test

- Testler donanım anahtarı gerektirmez ve hiçbir kalıcı anahtar oluşturmaz.
- `TestHardwareSignature`, FIDO2 imza düzenini benzetilmiş bir authenticator ile üretir. OpenSSH'nin `ssh-keygen -Y verify`'ı ve Cookie'nin doğrulayıcısı bu imzada aynı sonuca varır.
- Yazılım anahtarı yolu (`ssh-keygen -Y sign`) geçici bir `ssh-keygen -t ed25519` anahtarıyla sınanır.
- Gerçek bir FIDO2 cihazıyla uçtan uca imza, anahtar kurulduktan sonra proje sahibinin makinesinde doğrulanacak.
