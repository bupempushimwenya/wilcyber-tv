import java.util.Properties

plugins {
    alias(libs.plugins.android.application)
}

val keystoreProps = Properties().apply {
    val f = rootProject.file("keystore.properties")
    if (f.exists()) f.inputStream().use { load(it) }
}

android {
    namespace = "com.ignitius.tvplayer"
    compileSdk {
        version = release(37)
    }

    defaultConfig {
        applicationId = "com.ignitius.tvplayer"
        minSdk = 26
        targetSdk = 34
        versionCode = 3
        versionName = "1.3"

        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        ndk { abiFilters += "arm64-v8a" }
    }

    // extracts libtvserver.so so it can be executed
    packaging { jniLibs { useLegacyPackaging = true } }

    signingConfigs {
        create("release") {
            storeFile = rootProject.file(keystoreProps.getProperty("RELEASE_STORE_FILE"))
            storePassword = keystoreProps.getProperty("RELEASE_STORE_PASSWORD")
            keyAlias = keystoreProps.getProperty("RELEASE_KEY_ALIAS")
            keyPassword = keystoreProps.getProperty("RELEASE_KEY_PASSWORD")
        }
    }

    buildTypes {
        // debug and release use the same key, so either APK installs over the other
        getByName("debug") {
            signingConfig = signingConfigs.getByName("release")
        }
        getByName("release") {
            signingConfig = signingConfigs.getByName("release")
        }
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_11
        targetCompatibility = JavaVersion.VERSION_11
    }
}

dependencies {
    implementation("androidx.fragment:fragment-ktx:1.8.5")
    implementation("androidx.core:core-ktx:1.13.1")
    implementation("androidx.activity:activity-ktx:1.9.3")
    implementation("org.videolan.android:libvlc-all:3.6.0")   // if it won't resolve, use 3.6.2
}