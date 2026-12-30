# M18.1 — Acer turu 2

Proje sahibinin listesi, sırayla. Her maddede: ne yapıldı, neyle denendi, ne eksik. "Acer" test dizüstüsüdür (AMD Ryzen 5 4500U); orada yalnız tek seferlik deneme çekirdekleri çalıştırıldı, kurulu sistem değişmedi.

## 1. Belleğin tamamı

- **Yapılan:** UEFI haritasındaki bütün kullanılabilir bölgeler kullanılıyor; önceden yalnız en büyük bölge alınıyordu.
- **Kanıt:** Acer'da `MemTotal` 7 668 912 kB. QEMU'da iki mimaride, parçalı bellek haritasıyla.
- **Sınır:** tmpfs hâlâ 256 MB.

## 2. Donma bekçisi ve sıcaklık

- **Yapılan:** AMD yonga kümesinin bekçisi (`amdfch`, `/dev/watchdog`) ve işlemci sıcaklığı (`amdtemp`, Linux'taki `k10temp` adıyla hwmon). Cookie OS bekçiyi her düzgün açılışta kurar; sıcaklık Sistem İzleyicisi'nde ve Ayarlar'da.
- **Kanıt:** Acer'da bekçiyle 8 dakikadan uzun çalıştı, 48 °C okundu. `cookie-os/tests/kernel/init.sh` geçti.
- **Denenmedi:** gerçek bir donmada makinenin yeniden başlaması.

## 3. Disk günlüğü (ext4)

- **Yapılan:** günlüğün yazma sırası, yeniden oynatma ve hata durumları düzeltildi; ayrıntı `ARCHITECTURE.md`.
- **Kanıt:** yazma sırasında kesilen elektriğin taklidi, iki mimaride, Cookie'nin diskini Linux ve Linux'un diskini Cookie açarak: `e2fsck` temiz, `fsync` edilmiş dosyalar eksiksiz, yabancı ya da eski bayt yok. Acer'ın kökü ext4 olarak bu çekirdekle açıldı.
- **m08 gate:** ilk koşuda iki mimaride birer adım kaldı (`fault-ext4-write`): test hatayı 24. yazmaya koyuyordu, bu yazma artık dosya değil günlük bloğuydu. Testin yeri değiştirildi, adım tek başına iki mimaride geçti.

## 4. Kamera, dahili mikrofon, HDMI sesi

- **Kamera:** USB görüntü sınıfı (UVC; YUYV, NV12, MJPEG; ayarlar) eşzamanlı (isochronous) USB aktarımıyla, `/dev/videoN` olarak V4L2. Cookie OS'de **Kamera** uygulaması (canlı görüntü, fotoğraf, ayna; Klasik ve Modern, Türkçe ve İngilizce) ve başka uygulamalar için sorulan `camera` izni (platform düzeyi 2). Flatpak uygulamaları kamerayı göremez.
- **Mikrofon:** AMD ses yardımcı işlemcisindeki sayısal mikrofonlar (`amdmic`), ses kartının kayıt aygıtı olarak.
- **Kanıt, Acer:** MJPEG ve YUYV, üçer boyut, hatasız; durdurup yeniden başlatma; 10 ayar okundu. Mikrofon 48 kHz, oda gürültüsü makul düzeyde. Yalnız sayılar tutuldu, görüntü ve ses kaydedilmedi.
- **Kanıt, QEMU:** Kamera uygulaması ve izin, yapay kameralı deneme çekirdeğiyle (`cookie-os/tests/kernel/camera`): 19 denetim; uygulama platformu: 33 denetim. Birim testleri ve USB tanımlayıcıları için fuzz.
- **Denenmedi:** Kamera uygulamasının kendisi gerçek kamerayla; görüntü ve ses kalitesi (gözle ve kulakla bakılmalı).
- **HDMI sesi yapılmadı.** Ses, görüntü ile aynı kablodan ekran motorunun ürettiği akışla gider; Cookie ekran motorunu sürmez, yalnız UEFI'nin bıraktığı görüntüyü kullanır ve dış ekran açmaz. Yalnız ses yongasını sürmek ses çıkarmazdı. İş, ekran kartı planının (madde 7) parçası.

## 5. IPv6 ve takas alanı

- **IPv6:** parçalama, yol MTU'su, komşu denetimi, MLDv2, yönlendiricinin bildirdiği ad sunucuları, donanım adresini belli etmeyen kalıcı adres, `disable_ipv6`. Cookie OS ad sunucularını DHCP'ninkilerle birlikte kullanır.
- **Takas:** `swapon`/`swapoff`, disk, bölüm ya da ext4 dosyası; şifreli ve değişikliğe karşı denetimli; cgroup sınırları. Cookie OS ilk açılışta `/var/swap` dosyasını ayırır: belleğin yarısı, en çok 4 GB ve boş yerin onda biri; `svc disable swap` ile kapanır.
- **Kanıt:** Linux 6.12 ile satır satır, iki mimaride fark 0: `ip6` 118 satır, `swap` arm64 62, amd64 41 satır (amd64'te `swap` iki parça hâlinde koşuldu, sonradan kısaltılan iki satır dışında aynı adımlar). Takas denemesi 512 MB bellekte 600 MB'lık süreç, beş süreç birden, `fork`, `mremap`, `mprotect`, `mlock`, dört iş parçacığı ve dolu alandan `swapoff` içerir; bozuk sayfa 0. IPv6 girdisi için fuzz 2,3 milyon koşu. `m03`, `m04` geçti.
- **Yolda bulunanlar:** birim testi, neredeyse dolu alanda boş yerin görülmediği bir hatayı; Linux ile aynı deneme, alanın ilk yerinden geriye doğru önden okurken hiç dokunulmamış bir sayfanın takasta sanıldığı bir hatayı gösterdi. İkisi de düzeltildi.
- **Sınırlar:** paylaşılan bellek, tmpfs ve `fork` sonrası paylaşılan sayfalar takasa gitmez; diske uyku yok; DHCPv6 ve programların IPv6 çok noktaya yayın grupları yok.
- **Denenmedi:** Acer'da takas ve gerçek bir IPv6 ağı.
