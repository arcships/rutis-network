plugins {
    id("com.android.application")
    kotlin("android")
    id("com.google.devtools.ksp")
}

android {
    namespace = "arcships.binder.client"
    compileSdk = 34
    defaultConfig {
        applicationId = "arcships.binder.demo.client"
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
        implementation("io.github.arcships:rutis:0.26.0")
    }
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-android:1.10.2")
    ksp("io.github.arcships:rutis-ksp:0.26.0")
    androidTestImplementation("androidx.test:runner:1.6.2")
    androidTestImplementation("androidx.test.ext:junit:1.2.1")
}
