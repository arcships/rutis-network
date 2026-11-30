plugins {
    id("com.android.library")
    kotlin("android")
}
android {
    namespace = "arcships.rcp.host"
    compileSdk = 34
    defaultConfig { minSdk = 29 }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    sourceSets["main"].java.srcDir("../host/src/main/kotlin")
}
kotlin { jvmToolchain(17) }
dependencies {
    api(project(":android"))
    api("io.github.arcships:rutis:0.25.0")
    implementation(libs.coroutines)
}
