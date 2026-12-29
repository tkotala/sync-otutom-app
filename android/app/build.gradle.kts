import java.util.Properties

plugins { id("com.android.application") }

val klic = Properties().apply { rootProject.file("key.properties").takeIf { it.exists() }?.inputStream()?.use { load(it) } }

android {
    namespace = "com.otutom.sync"
    compileSdk = 36
    defaultConfig {
        applicationId = "com.otutom.sync"
        minSdk = 30 // správa všech souborů
        targetSdk = 36 // 37 až po zkoušce ACCESS_LOCAL_NETWORK, viz docs/ARCHITEKTURA.md
        versionCode = (System.getenv("CISLO") ?: "1").toInt()
        versionName = System.getenv("SESTAVENI") ?: "vývoj"
        ndk { abiFilters += "arm64-v8a" }
    }
    // direct = web, GitHub, Quick Share; play = Obchod Play (stejný název i klíč, bez vlastních aktualizací a Shizuku), viz docs/play/README.md
    flavorDimensions += "cesta"
    productFlavors {
        // Verze z webu má číslo vždy o 1 000 000 vyšší než ta z Play, jinak by ji Play mohl přepsat (docs/play/README.md). Po prvním vydání už NEJDE snížit.
        create("direct") { dimension = "cesta"; versionCode = 1_000_000 + (System.getenv("CISLO") ?: "1").toInt() }
        create("play") { dimension = "cesta" }
    }
    signingConfigs {
        create("release") {
            if (klic.isNotEmpty()) {
                storeFile = file(klic.getProperty("storeFile"))
                storePassword = klic.getProperty("storePassword")
                keyAlias = klic.getProperty("keyAlias")
                keyPassword = klic.getProperty("keyPassword")
            }
        }
    }
    buildTypes { release { isMinifyEnabled = false; signingConfig = signingConfigs.getByName("release") } }
    lint { checkReleaseBuilds = false }
}

dependencies {
    implementation(files("libs/jadro.aar"))
    implementation("com.journeyapps:zxing-android-embedded:4.3.0")
    // Skener si o přístup ke kameře říká přes androidx.core, ale mezi svými závislostmi ho neuvádí; bez něj aplikace padá.
    implementation("androidx.core:core:1.17.0")
    "directImplementation"("dev.rikka.shizuku:api:13.1.5") // hlídání běhu, viz Drzeni.kt
    "directImplementation"("dev.rikka.shizuku:provider:13.1.5")
}
