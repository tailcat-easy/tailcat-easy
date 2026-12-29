import java.io.File

plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
}

fun computeVersionCode(verName: String): Int {
    val trimmed = verName.trim().removePrefix("v")
    val base = trimmed.substringBefore("-")
    val pre = trimmed.substringAfter("-", "")
    val parts = base.split(".")
    if (parts.size >= 3) {
        val major = parts[0].toIntOrNull()
        val minor = parts[1].toIntOrNull()
        val patch = parts[2].toIntOrNull()
        if (major != null && minor != null && patch != null && major >= 0 && minor in 0..99 && patch in 0..99) {
            val preSlot = when {
                pre.isEmpty() -> 99
                else -> {
                    val lower = pre.lowercase()
                    val num = Regex("(\\d+)").find(lower)?.groupValues?.get(1)?.toIntOrNull() ?: 0
                    when {
                        lower.startsWith("rc") -> (60 + num).coerceIn(60, 98)
                        lower.startsWith("beta") -> (30 + num).coerceIn(30, 59)
                        lower.startsWith("alpha") -> (1 + num).coerceIn(1, 29)
                        else -> (1 + num).coerceIn(1, 29)
                    }
                }
            }
            val code = major * 1_000_000 + minor * 10_000 + patch * 100 + preSlot
            if (code > 0) return code
        }
    }
    return 1
}

val resolvedVersionName = (project.findProperty("versionName") as String?)
    ?.trim()
    ?.removePrefix("v")
    ?.takeIf { it.isNotEmpty() }
    ?: "0.0.0-dev"

val resolvedVersionCode = (project.findProperty("versionCode") as String?)
    ?.trim()
    ?.toIntOrNull()
    ?: computeVersionCode(resolvedVersionName)

android {
    namespace = "dev.tailcateasy.app"
    compileSdk = 35

    defaultConfig {
        applicationId = "dev.tailcateasy.app"
        minSdk = 24
        targetSdk = 35
        versionCode = resolvedVersionCode
        versionName = resolvedVersionName
    }

    signingConfigs {
        // CI passes unset secrets as empty strings, so treat blank as unset.
        fun cfg(env: String, prop: String): String? =
            System.getenv(env)?.takeIf { it.isNotBlank() }
                ?: (project.findProperty(prop) as String?)?.takeIf { it.isNotBlank() }
        val keystorePath = cfg("ANDROID_KEYSTORE_PATH", "androidKeystorePath")
        val keystorePassword = cfg("ANDROID_KEYSTORE_PASSWORD", "androidKeystorePassword")
        val keyAliasEnv = cfg("ANDROID_KEY_ALIAS", "androidKeyAlias")
        val keyPasswordEnv = cfg("ANDROID_KEY_PASSWORD", "androidKeyPassword")

        if (!keystorePath.isNullOrBlank() && File(keystorePath).exists() &&
            !keystorePassword.isNullOrBlank() && !keyAliasEnv.isNullOrBlank()
        ) {
            create("release") {
                storeFile = File(keystorePath)
                storePassword = keystorePassword
                keyAlias = keyAliasEnv
                keyPassword = keyPasswordEnv ?: keystorePassword
            }
        }
    }

    buildTypes {
        release {
            isMinifyEnabled = false
            proguardFiles(
                getDefaultProguardFile("proguard-android-optimize.txt"),
                "proguard-rules.pro"
            )
            signingConfig = signingConfigs.findByName("release")
                ?: signingConfigs.getByName("debug")
        }
        debug {
            applicationIdSuffix = ".debug"
            versionNameSuffix = "-debug"
        }
    }

    packaging {
        jniLibs {
            // Required on Android 10+ (W^X SELinux) so libtailcat_easy.so is
            // extracted to nativeLibraryDir and can be executed directly.
            useLegacyPackaging = true
            keepDebugSymbols += "**/libtailcat_easy.so"
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    testOptions {
        unitTests.isReturnDefaultValues = true
    }
}

dependencies {
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("androidx.appcompat:appcompat:1.7.0")
    implementation("androidx.activity:activity-ktx:1.9.2")

    testImplementation("junit:junit:4.13.2")
    testImplementation("org.json:json:20240303")
}
