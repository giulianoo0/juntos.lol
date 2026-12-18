plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.android)
    alias(libs.plugins.kotlin.compose)
}

// The TV app: Android TV and TV boxes, a spectator of what a phone mirrors (web/src/tv as Compose).
android {
    namespace = "lol.juntos.tv"
    compileSdk = 36

    defaultConfig {
        applicationId = "lol.juntos.tv"
        // Boxes still ship Android 7.
        minSdk = 24
        targetSdk = 36
        versionCode = providers.gradleProperty("juntos.versionCode").orNull?.toInt() ?: 1
        versionName = providers.gradleProperty("juntos.versionName").orNull ?: "0.1.0"
        buildConfigField("String", "BASE_URL", "\"https://juntos.lol\"")
    }

    val keystore = System.getenv("JUNTOS_KEYSTORE")
    signingConfigs {
        if (keystore != null) {
            create("release") {
                storeFile = file(keystore)
                storePassword = System.getenv("JUNTOS_KEYSTORE_PASSWORD")
                keyAlias = System.getenv("JUNTOS_KEY_ALIAS")
                keyPassword = System.getenv("JUNTOS_KEY_PASSWORD")
            }
        }
    }

    buildTypes {
        debug {
            // The local stack seen from the emulator, or another one: -Pjuntos.baseUrl=https://juntos.lol
            val base = providers.gradleProperty("juntos.baseUrl").orNull ?: "http://10.0.2.2:8090"
            buildConfigField("String", "BASE_URL", "\"$base\"")
        }
        release {
            signingConfig = signingConfigs.findByName("release")
            isMinifyEnabled = false
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    kotlinOptions { jvmTarget = "17" }
    buildFeatures {
        compose = true
        buildConfig = true
    }
}

dependencies {
    implementation(project(":core"))
    implementation(project(":design"))
    implementation(project(":player"))
    implementation(project(":update"))
    implementation(libs.androidx.core.ktx)
    implementation(libs.androidx.activity.compose)
    implementation(libs.androidx.lifecycle.runtime.compose)
    implementation(libs.zxing.core)
    implementation(libs.kotlinx.coroutines.android)
    debugImplementation(libs.compose.ui.tooling)
    testImplementation(libs.junit)
}
