plugins {
    id("com.android.application")
    kotlin("android")
    id("com.google.devtools.ksp")
}

android {
    namespace = "arcships.binder.server"
    compileSdk = 34
    defaultConfig {
        applicationId = "arcships.binder.demo.server"
        minSdk = 29
        targetSdk = 34
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}
kotlin { jvmToolchain(17) }

dependencies {
    val aar = providers.gradleProperty("binderAar").orNull
    if (aar == null) {
        implementation(project(":library"))
    } else {
        implementation(files(aar))
        implementation("io.github.arcships:rutis:0.25.2")
    }
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.10.2")
    ksp("io.github.arcships:rutis-ksp:0.25.2")
}
