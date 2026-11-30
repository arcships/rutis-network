plugins {
    id("com.android.library")
    kotlin("android")
    id("com.google.devtools.ksp") version "2.2.21-2.0.4"
}
android {
    namespace = "arcships.rcp.host"
    compileSdk = 34
    defaultConfig {
        minSdk = 29
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    val mode = if (providers.gradleProperty("rcpCandidate").orNull == "true") "candidate" else "baseline"
    sourceSets["androidTest"].java.srcDirs("../host/src/interop/kotlin", "../host/src/$mode/kotlin")
    sourceSets["main"].java.srcDir("../host/src/main/kotlin")
}
kotlin { jvmToolchain(17) }
dependencies {
    api(project(":android"))
    api("io.github.arcships:rutis:0.25.0")
    implementation(libs.coroutines)
    add("kspAndroidTest", "io.github.arcships:rutis-ksp:0.25.0")
    androidTestImplementation("io.ktor:ktor-server-cio:3.3.2")
    androidTestImplementation("io.ktor:ktor-server-websockets:3.3.2")
    androidTestImplementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.9.0")
    androidTestImplementation("androidx.test:runner:1.6.2")
    androidTestImplementation("androidx.test.ext:junit:1.2.1")
}
