# M20.1 — Büyük uygulamalar

Proje sahibinin sekiz maddelik listesi (2026-12-31). Uygulamalar Flathub'dan değiştirilmeden alındı, yalnız test girdisidir; depoda ve sürümde yer almazlar. Aksi yazılmadıkça her şey yalnız QEMU'da denendi.

## Uygulamalar ne yapabiliyor

| Uygulama | ARM64 | x86-64 | Yapabildiği | Yapamadığı |
|---|---|---|---|---|
| LibreOffice | 12/12 | 12/12 | Belge yazar, kaydeder, kapatıp yeniden açar, panoya kopyalar, PDF verir; Calc hesap yapar | Impress, Draw ve makrolar denenmedi |
| GIMP | 11/11 | geçti (11 adım); X11 yüzü 13/13 | Resim açar, boyar, renkleri çevirir, katmanlı kaydeder, dışa aktarır; Dosyalar kendi türünü onunla açar | İlk açılış eklentileri taradığı için öykünmede 10–15 dakika sürer; tarayıcı ve yazıcı denenmedi |
| Firefox | geçti (Chromium ile birlikte 20/20) | 21/21 | Sayfa gezer, form doldurur, ses ve video çalar | WebGL yok |
| Chromium | geçti | 20/20 | Aynısı; güvenlik kutusu açık (`chrome://sandbox` denetlendi) | WebGL yok |
| Blender | Flathub'da ARM64 sürümü yok | penceresi açıldı, 48 saniyede içi çizilmedi | Penceresiz (`-b`) çalışır: betikle sahne kurar, `.blend` dosyası kaydeder | Arayüzü kullanılamadı: pencere başlığıyla geldi, 48 saniye sonra içi hâlâ düz griydi; daha uzun beklenmedi. 3B için grafik sürücüsü yok |

## 1–2. Nasıl denendi

`cookie-os/tests/kernel/bigapps.py`, klavye ve fareyle, uygulamayı menüden açarak. Paketler Flathub'ın kendi dosyalarıdır; içlerinde hiçbir şey değiştirilmedi. ARM64 bu Mac'in işlemcisinde (HVF), x86-64 öykünmeyle (TCG) koşar; gerçek bir x86-64 işlemcide denenmedi.

Sınamaya özgü olup kullanıcının göreceğinden ayrılan üç şey:

- **Firefox'un kullanım koşulları penceresi.** Kabul edilmedi. Mozilla'nın sınamalar için koyduğu ayarla (`termsofuse.bypassNotification`) yalnız deneme profilinde atlandı.
- **x86-64'te Firefox'un ekran hızı** deneme profilinde düşürüldü; nedeni en altta.
- **Öykünmede ses** yalnız "duyuluyor mu" diye bakılır. Temiz çaldığını ARM64 koşusu gösterir.

x86-64'teki Firefox koşularında "sayfanın sakladığı veri kayboluyor" gibi görünen sonuç sınamanın hatasıydı: Firefox yeni sekme sayfasındaki küçük resim için sayfayı arka planda bir kez daha yüklüyor, sınama onun cevabını kendi yüklemesininki sanıyordu. Veri diskte ve yeniden açılışta yerindeydi.

**GIMP'in x86-64'te çökmesi bir çekirdek hatasıydı, düzeltildi.** GIMP çalışırken derlediği kodu yazılabilir ve çalıştırılabilir bellekte tutar. Süreç `fork` yapınca çekirdek bu sayfaları yazınca-kopyala yapıyor, o sırada çalıştırma iznini düşürüyordu; eklentilerini tek tek başlatan GIMP bir sonraki çağrıda çöküyordu. Hata bu sürümde gelen izinle birlikte doğmuştu, yayımlanmış bir sürümde yoktur. `tests/m11/swap/rwx.go` içindeki yeni adım eski çekirdeği çökertir, düzeltilmişi iki mimaride Linux 6.12 ile aynı sonucu verir.

**Dosyalar'dan ikinci kez açılan uygulama ilkini düşürüyordu, düzeltildi.** GIMP çalışırken Dosyalar'dan resim açılınca ikinci bir GIMP süreci başlar, dosyayı ilkine verip biter. `cookie-flatpak` o anda ilkinin de haklarını siliyordu; ilki kendi korumalı alt süreçlerini (GIMP'te resim yükleyicisi) artık başlatamıyor ve çöküyordu. Haklar artık her süreç için ayrı tutulur. Çökme bir kez, x86-64 X11 koşusunda görüldü; son koşuda ilk süreç ikinciden önce bittiği için aynı sıra oluşmadı. Hatayı gösteren ayrı sınamadır: `tests/kernel/flatpak.py` içindeki yeni adım eski kodda `LimitsExceeded` ile düşer, yenisinde geçer (48/48).

**İndirme miktarı: izin verilen 8 GB büyük olasılıkla aşıldı.** Gerçek bayt sayısı kaydedilmedi; bu, yapılması gerekirken yapılmamış bir ölçümdür. Dokuz tam kurulum Flathub'ın bildirdiği indirme boyutlarıyla 7,4–8,9 GB eder (aralık, iki grafik eklentisinin ortak dosyalarının bir mi iki kez mi indiğinin bilinmemesindendir). Yarıda kesilen ya da yinelenen üç kurulum en çok 2,6 GB ekler; Flathub dışındaki kaynak ve derleme paketleri bu sayıların dışındadır. GIMP x86-64'te iki kez, GNOME çalışma ortamı ayrıca iki kez indirildi; imajlar silinmeseydi bu gerekmezdi. Fark edilince indirme durduruldu, Blender bu yüzden 48 saniyeden uzun izlenmedi.

## 3. Video ve ses biçimleri

Koşullar resmi sayfalardan doğrulandı (2026-12-31; 2027-01-02'de yeniden okundu):

| Biçim | Resmi kaynak | Ne diyor |
|---|---|---|
| AV1 | [AOMedia patent lisansı 1.0](https://aomedia.org/license/patent-license/) | Her uygulama için ücretsiz patent lisansı |
| VP9, VP8 | [WebM belirtim lisansı](https://www.webmproject.org/license/bitstream/) | Google'ın patentleri için ücretsiz; belirtimi uygulayan başka kodu, yani bizim çözücüyü de kapsar |
| Opus | [Opus lisansı](https://opus-codec.org/license/) | Gereken patentler için ücretsiz lisans |
| H.264 | [OpenH264 ikili dosya lisansı](https://www.openh264.org/BINARY_LICENSE.txt) | Cisco'nun kendi dosyası kullanıcının bilgisayarına ayrıca inmeli, kullanıcı açıp kapatabilmeli. Depodaki kopya bugünküyle aynı |
| AAC-LC | [Via LA AAC programı](https://via-la.com/licensing-programs/aac/) | **Havuz AAC-LC'yi hâlâ lisansladığı teknolojiler arasında sayar** ve ürün başına ücret ister |

| Biçim | Nasıl | Kanıt |
|---|---|---|
| AV1 | `cookie-decode` paketi (dav1d, kaynaktan derlenir) | Her kare FFmpeg'in çözdüğüyle bayt bayt aynı |
| VP9, VP8, Opus, Vorbis, FLAC | Kendi Go çözücülerimiz | Aynı ölçüt |
| AAC-LC | Kendi Go çözücümüz; HE-AAC çalınmaz, nedeni söylenir | 17 dosyada FFmpeg ile aynı ses |
| H.264 | Cisco'nun derlediği OpenH264: kullanıcı onay verince Cisco'nun sunucusundan iner, SHA-256'sı denetlenir. Biz dağıtmayız, derlemeyiz | Onay yokken inmez, bozuk dosya reddedilir; Cisco'nun deneme akışları |
| H.265 | Yok; oynatıcı bunu söyler | — |

- Çözücü ayrı, yetkisiz bir süreçtir (seccomp; dosya ve ağ yok). Bozuk film yalnız onu düşürür.
- **Açık risk:** AAC-LC, proje sahibinin kararıyla (Fedora'nın yaptığı gibi) vardır; ama yukarıdaki sayfa onu ücretsiz saymaz. Hukukçuya sorulmadı.

## 4. Kamera, ekran paylaşımı, yazdırma, uyanık tutma

Denemede GNOME 51 çalışma ortamının değiştirilmemiş PipeWire kitaplığı ve GStreamer'ı kullanıldı. İki stilde, Türkçe ve İngilizce.

**Yalnız ARM64'te sınandı (17/17). x86-64'te bu sınama hiç koşmadı:** GNOME çalışma ortamının x86-64 sürümünü ister (Flathub'ın bildirdiği boyutlarla 0,6–0,75 GB) ve indirme sınırı dolmuştu. Kod iki mimaride aynıdır, ama bu x86-64 için kanıt sayılmaz.

| İş | Sonuç |
|---|---|
| Kamera | Sorulur; hayır denince görüntü yoktur, evet denince doğru renkler gelir, kullanıcıya söylenir, izin Ayarlar'dadır. Yapay kameralı deneme çekirdeğiyle |
| Ekran paylaşımı | Her seferinde sorulur: bütün ekran ya da bir pencere. Gelen görüntü ekranla aynı; boyutu değişen pencere izlenir; kırmızı işaretten durdurulunca uygulama bunu öğrenir |
| Yazdırma | PDF dosyasına. PDF olmayan içerik yazılmaz, yarım dosya kalmaz |
| Uyanık tutma | Uyku ve ekran kilidi; istek kapanınca biter |

**Yolda bulunan hata:** Flatpak uygulamalarının `/tmp`'si 32 MB'lık `/run` içindeydi. Bir uygulama onu doldurunca masaüstünün kendi programları da kapanıyordu. Oturumun artık kendi alanı var (belleğin dörtte biri) ve pencere belleği dosya sistemine bağlı değil.

**Sınırlar:** yazıcı sürücüsü yok; paylaşım seçimi hatırlanmaz (ScreenCast 4); ekran kaydına ses katılmaz; görüntüler bellekte kopyalanır, grafik hızlandırma yoktur. Gerçek kamerayla ve gerçek bir görüntülü görüşmeyle denenmedi.

## 5. X11 uygulamaları (Xwayland)

Neden ve güvenlik sınırı: [ADR-0013](../adr/0013-xwayland.md). Xwayland 26.1.0 kaynaktan derlenir; çalışan her X11 uygulaması kendi sunucusunu alır, pencere yöneticisi masaüstüdür. Flatpak'ın kendi araçlarıyla derlenen iki X11 deneme programıyla sınanan: iki stilde çerçeve ve düğmeleri, boyutlandırma, menüler, klavye (Türkçe ve ABD), fare, iki yönlü pano, birbirini görememe, yanıt vermeyen program, yalan söyleyen X sunucusu. ARM64 75/75, x86-64 75/75.

Gerçek uygulamaların X11 yüzü: Firefox ve Chromium, paketlerinin yalnız izin satırı değiştirilerek (`sockets=x11`) x86-64'te denendi: Firefox 23/23, Chromium 22/22, GIMP 13/13. Sayfa, yazma, sürükle-bırak, dosya alıp verme ve film çalıştı.

**Xwayland'in çökmesi düzeltildi.** İlk tam koşuda bir kez görülmüş ("Segmentation fault at address 0x8"), yinelenememişti; X11 yüzüyle açılan Firefox her seferinde tetikledi. Yeni `ptrace` ile yeri bulundu: masaüstünün verdiği klavye haritasında gösterge (Caps Lock, Num Lock lambası) tanımı yoktu, X sunucusu bu durumda boş bir adrese gidiyor (`Xi/exevents.c`). Haritaya göstergeler eklendi. Sınamaya eklenen adım eski haritayla sunucuyu çökertiyor, yenisiyle geçiyor.

## 6. Küçük açıklar

**Hata ayıklama (`ptrace`).** İzleme, adım adım yürütme, sistem çağrısı durakları, olaylar (fork, vfork, clone, exec, exit, seccomp), SEIZE/INTERRUPT/LISTEN, yazmaç kümeleri, `/proc/PID/mem`. Özel sınama Linux 6.12 ile satır satır karşılaştırılır (`tests/m11/ptrace`): ARM64 181 satır, 0 fark, x86-64 181 satır, 0 fark. Debian'ın `strace` ve `gdb`'si (`tests/m09/disk/cookie/tests/75-debug.sh`): ARM64 135 satır, 0 fark, x86-64 da 0 fark.

**Uzaktan adım adım.** `cookie deploy -debug`, sonra `cookie debug -step AYGIT UYGULAMA`: program kendi kutusunda ilk komutunda bekler, Delve 1.28.0 kutunun dışından bağlanır, geliştiricinin bilgisayarındaki `dlv` ya da düzenleyici Cookie Connect üzerinden konuşur. Kesme noktası, satır satır ilerleme, çağrı yığını, değişkenler, Ctrl-C ile durdurma ve hata ayıklayıcıyı kapatınca programın da bitmesi denendi. Sonuncusu ilk koşularda bozuktu: ayrılırken kuyrukta kalan bir SIGSTOP programı ya da kutusunu durdurulmuş bırakıyordu (`internal/sandbox/hold_linux.go`, `internal/apps/debug_linux.go`). Bağlantı noktası yalnız geliştiricinin kendi bilgisayarında açılır. Aygıtta `delve` paketi yoksa ne kurulacağı söylenir.

**Seste 2 ms'lik boşluk.** Karıştırıcının öne aldığı pay, gecikmeyi ancak boşluk olduktan sonra büyütüyordu; artık önceden büyütüyor. ARM64'te 1 ve 4 işlemciyle, GitHub'daki firmware ile 1 işlemciyle ve x86-64'te M14'ün ses sınaması geçti; karıştırıcı bir koşuda 2 ms geciktiği hâlde duyulan seste boşluk yoktu.

**cookie-desktop'ın SIGTRAP ile çökmesi.** Bir kez görüldü (x86-64, TCG; `runtime.exit`'ten sonraki dolguda). KVM'de 28.800, TCG'de 1.260 başlatmada yinelenmedi. **Nedeni bulunmadı**, düzeltilmiş sayılmaz.

## 7. GitHub testleri

Son çalıştırmada (`fbba834`, tam takım) iki mimari de kırmızıydı. Üç neden:

| Düşen | Neden | Ne yapıldı |
|---|---|---|
| ARM64 M08, bellek | **Çekirdek hatası.** Firmware'in kapanırken geri verdiği, çekirdeğin altında kalan bellek hiç kullanılmıyordu | Düzeltildi. Aynı firmware ile (QEMU 9.2.0'ınki) yeniden üretildi: 581 MiB yerine 709 MiB |
| ARM64 M14, ses (1 CPU) | **Çekirdek hatası.** Çalan sesin içinde 9 ms'lik boşluk; 6. maddedeki karıştırıcı | Düzeltme o çalıştırmadan sonra yazıldı, gönderilmemişti |
| x86-64 M14, ses | **Sınama ortamı.** Oradaki QEMU 11.1.4 (burada 11.2.0) `-icount` ile "Bad icount read" deyip kapanıyor | O QEMU'da bu seçenek olmadan yeniden başlatılır ve bu yazılır |

Düzeltmelerle koşan çalıştırma (`e56bfc8`, `quick`) ARM64'teki iki çekirdek hatasının gittiğini gösterdi, ama iki mimari yine kırmızıydı. Kalan üçü çekirdekte değil, sınamaların yavaş makineyle ilgili varsayımlarındaydı:

| Düşen | Neden | Ne yapıldı |
|---|---|---|
| ARM64 M08, `watchdog-hang` | Makineyi donduran program, çekirdek kendiliğinden kapandıktan sonra başlıyordu; kayıtta `frozen` satırı yok | Açılan ilk program 8 saniye yaşar. Program 3 saniye geciktirilerek aynı hata burada üretildi; yeni sınama aynı gecikmeyle geçer. `control` adımı da aynı biçimde düzeltildi |
| x86-64 M08, `futex` | Uyanan iş parçacığına 60 ms tanınıyordu; farklı olan yalnız görülme anıydı (Linux'ta 1., Cookie'de 2. ölçüm) | 250 ms |
| x86-64 M14, ses | QEMU 11.1.4 talimat sayamayınca ses bilgisayarın saatine bağlanır ve QEMU'nun ses kartı parça düşürür | O durumda yalnız hangi tonların hangi sırayla ve en az yarısı kadar duyulduğu, sağ/sol ve sonuçlar denetlenir. **Boşluklar orada sınanmaz**; bu ARM64'te ve yerelde sınanır |

Değişikliklerden sonra M08 ve M14 burada iki mimaride de geçti (ARM64 29/29 ve 2/2, x86-64 30/30 ve 24/24).

**Bu düzeltmelerin GitHub sonucu (`f661c61`, `quick`): iki mimari de yeşil.** M08 ARM64 29/29, x86-64 30/30; M14 2/2 ve 9/9. M09, M10 ve M11 bu katmanda orada koşmaz (atlanmış sayılır); onların kanıtı yerel gate'tir.

## 8. Gate ve 0.1.15

| Mimari | Kaynak | Sonuç |
|---|---|---|
| ARM64 | `a7ed92e` | M00–M11 ve M14, 13 takımın 13'ü tek koşuda geçti (317 s) |
| x86-64 | `e56bfc8` | M00–M11 ve M14, 13 takımın 13'ü tek koşuda geçti (789 s) |

İki kaynağın çekirdeği aynıdır (`0290cd4`); aradaki tek fark ARM64'te `swap` sınamasının süre sınırıdır.

Buraya ilk denemede gelinmedi. Önceki x86-64 koşusunda M08, M09, M11 ve M14 düştü. M08'deki hata gerçekti ve düzeltildi (UEFI değişkenleri, aşağıda). Diğerleri sınamaların yüklü öykünmede tutmayan varsayımlarıydı: izleyicinin 100 ms'de başlaması, olayların geliş sırası, `gdb`'nin sütun genişliği, Linux'un konsol mesajının çıktıya karışması, kilidi açılan sayfanın ilk turda takasa gitmesi. ARM64'te `swap` bir kez 120 saniyede bitmedi. Dokuz kez daha koşuldu: tek başına 39–40 saniye, disk yükü altında 115–148 saniye sürdü, hiç takılmadı ve sayfa bozulmadı. Sınır x86-64'teki gibi 600 saniye yapıldı.

**Gate'in yakaladığı çekirdek hatası.** Çekirdeğin yazılır ve çalıştırılır bellek eşlememesi denetimi (ADR-0012), bellek izin tablosu olmayan PC'lerde firmware'in kendi sayfalarını da reddediyordu: UEFI değişkenleri ve onlarla çekirdek güncellemesi çalışmazdı. Düzeltildi (`shim/efirt.go`); yayımlanmış hiçbir sürümde yoktur.

Paketler iki mimaride derlendi (60'ar paket). Proje sahibi 2027-01-01'de imzalayıp `testing` kanalında yayımladı (sıra no 14). Yayından sonra denetlendi: iki dizinin imzası geçerli, 120 paketin hepsi dizinlerde, sunucudan indirilen altı paket sınananlarla aynı; iki çekirdek arşivinin imzası geçerli ve içindeki çekirdek sınananın aynısı. QEMU'da 0.1.14'ten 0.1.15'e yükseltme, program kurma, geri alma ve çekirdek değişimi: 16/16, iki mimaride. Sunucudaki eski sürüm kodu yeni paketlerin ve tariflerin hepsini okudu.

## Yolda ölçülen ama yapılmayan

Çekirdekte bir boru ya da soket değişince olay bekleyen herkes uyanıp kendine bakar. Firefox açılırken 95 saniyede 94 bin değişiklikte 3 milyon bakışın yalnız 21 bini işe yaradı. Yalnız ilgiliyi uyandıran bir deneme yapıldı: pencere 62 yerine 58 saniyede geldi, çekirdeğin harcadığı süre %11 azaldı (x86-64 TCG, 4 CPU, birer koşu). Kazanç tek koşuda gürültüden ayrılmadığı ve değişiklik her bekleyişi ilgilendirdiği için bu sürüme alınmadı. Firefox'un x86-64'te bazen hiç açılmamasının nedeni bu değildi: pencereden önce saniyede 60 kez çalışan kendi ekran saati, öykünmede bir vuruştan uzun sürüyor ve açılışı aç bırakıyor. Uzantı süreci 40 saniye durdurulunca pencere geldi. x86-64 sınamasının profili bu yüzden Firefox'un kendi ayarıyla (`layout.frame_rate`) daha seyrek vurur; profilsiz ilk açılış ARM64'te denenir. X11 yüzünde her resim iki kez daha kopyalandığı için 8 vuruş da fazla geldi: sayfa 5–8 dakika bekledi, 2 vuruşla 7 saniyede yüklendi. Gerçek x86-64 işlemcide denenmedi.

## Proje sahibini bekleyenler

- 0.1.15'in GitHub sürümleri.
- Acer'da elle denenecekler: kapak, tuşla uyanma, Bluetooth, WPA3, USB bellekler, uygulama izinleri, Flatpak, `su`, Kamera, bekçi, takas, evde IPv6, iki gerçek bilgisayar arasında paylaşılan klasör.
- Gerçek kamera ile görüntülü görüşme ve gerçek bir yazıcı (şimdilik yalnız PDF'e yazdırılıyor).
- Firefox ve Chromium'un gerçek bir x86-64 işlemcide denenmesi.
- Ekran kartı sürücüsü kararı (G1, Mesa): WebGL ve 3B buna bağlı.
- AAC-LC'nin kalan patent riski; bir hukukçuya sorulmadı.
