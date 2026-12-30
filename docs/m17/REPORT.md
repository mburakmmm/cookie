# M17 — Cookie ID, site ve geliştirici portalı

Tarih: 2026-12-30. Kod: cookie-os deposu (`internal/site`, `internal/webauthn`, `cmd/cookie-site`, `internal/repo`). Yalnız yerelde kuruldu ve denendi; Mac mini'ye kurulmadı, internete açılmadı.

## Ne var

| Parça | Ne yapar |
|---|---|
| Cookie ID | Geçiş anahtarıyla hesap, sekiz kurtarma kodu, açık oturumlar, verileri indirme, hesabı silme; istenirse GitHub bağlama |
| Site | Tanıtım, uygulama listesi, geliştirici belgeleri; Türkçe ve İngilizce, açık ve koyu, telefonda da |
| Geliştirici portalı | Başvuru ve onay, alan adı kanıtı (DNS), imza anahtarları, gönderilen paketler |
| İnceleme | Otomatik denetim, inceleyen, yönetici onayı, ret, askıya alma; her adım kayda geçer |
| Araçlar | `cookie login`, `publish`, `status`; `copkg login`, `sign-community`, `community` |
| Cookie'de | Mağazada "Başka geliştiricilerin uygulamaları" (kapalı gelir); geri çekilen uygulama açılmaz ve nedeni söylenir |

Yayının yolu: geliştiricinin imzası → denetim → inceleyen → yönetici → **sahibin bilgisayarında donanım anahtarıyla imza** → yayın. Sunucuda imza anahtarı yoktur.

## Kanıt

| Test | arm64 | x86-64 |
|---|---|---|
| Bütün yol gerçek PostgreSQL ile: başvuru, yayın, ret, askıya alma, hesap silme, yetkisiz erişim, yanlış ve eski anahtar, eski onay, GitHub (sahte sunucu) (`go test ./internal/site`) | geçti (ana makinede) | — |
| Geçiş anahtarı doğrulaması, bozuk girdi denemesi (503 bin girdi) | geçti (ana makinede) | — |
| Gerçek Chrome, sanal geçiş anahtarıyla: hesap açma, giriş, onay, 375 ve 1200 piksel, konsolda hata yok (`browser.sh`) | 10/10 (ana makinede) | — |
| Topluluk deposuna saldırılar: sistem adını almak, eski dizin, yabancı anahtar, ulaşılamayan depo (`go test ./internal/repo`) | geçti (ana makinede) | — |
| Cookie içinde bütün yol: araçla gönderme, onay, imza, mağazadan kurma, açma, geri çekme (`desktop.sh … community`) | 20/20 | 20/20 |
| Docker'da yerel kurulum (`server/site/local.sh up`), aynı Chrome denemesi | geçti | denenmedi |

İmza bu testlerde yazılım anahtarıyla yapıldı. Gerçek donanım anahtarıyla (Touch ID) `sign-community` denenmedi.

![Site](evidence/01-home.png)
![Hesap](evidence/02-account.png)
![Mağazadaki anahtar](evidence/03-store-source.png)
![Geri çekilen uygulama](evidence/04-taken-back.png)

## Bulunan ve düzeltilenler

- Geri çekilen uygulama açılmak istenince neden, ardından gelen "beklenmedik biçimde kapandı" iletisiyle siliniyordu.
- Mağaza geri çekilen uygulamada "Aç" düğmesini gösteriyordu.

## Yok ya da eksik

- E-posta yok: bildirimler yalnız sitede görünür.
- Hız sınırları tek sürecin belleğindedir; yeniden başlayınca sıfırlanır.
- Geri çekildiği sırada açık olan uygulama kapatılmaz; yeniden açılmaz.
- Alan adı kanıtı gerçek DNS ile denenmedi (testte sahte çözümleyici). GitHub girişi gerçek GitHub ile denenmedi.
- Gizlilik metni taslaktır; hukuki inceleme görmedi.

## İnternete açılmadan önce proje sahibinden beklenenler

Kalıcı alan adı (geçiş anahtarları ona bağlıdır), hesapların duracağı yer ve başka diskte yedek, KVKK/GDPR metinleri, e-posta hizmeti, istenirse GitHub OAuth uygulaması.

## İndirilen

`postgres:17.6-alpine` (Docker Hub resmi imajı, PostgreSQL lisansı, sha256 `ef257d85f76e48da1c64832459b59fcaba1a4dac97bf5d7450c77753542eee94`). Depoya girmedi.
