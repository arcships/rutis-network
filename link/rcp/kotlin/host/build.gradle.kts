plugins {
    `java-library`
    kotlin("jvm")
    id("com.google.devtools.ksp") version "2.2.21-2.0.4"
}

kotlin {
    jvmToolchain(17)
    val mode = if (providers.gradleProperty("rcpCandidate").orNull == "true") "candidate" else "baseline"
    sourceSets.test { kotlin.srcDirs("src/interop/kotlin", "src/$mode/kotlin") }
}
dependencies {
    api(project(":"))
    api("io.github.arcships:rutis:0.25.0")
    implementation(libs.coroutines)
    testImplementation(kotlin("test-junit5"))
    testRuntimeOnly("org.junit.platform:junit-platform-launcher:1.11.4")
    kspTest("io.github.arcships:rutis-ksp:0.25.0")
    testImplementation("io.ktor:ktor-server-cio:3.3.2")
    testImplementation("io.ktor:ktor-server-websockets:3.3.2")
    testImplementation("org.jetbrains.kotlinx:kotlinx-serialization-json:1.9.0")
}
tasks.test { useJUnitPlatform() }

tasks.register("interopClasspath") {
    dependsOn(tasks.testClasses)
    doLast { println(sourceSets.test.get().runtimeClasspath.asPath) }
}

tasks.register("interopSdkDir") {
    doLast { println(gradle.includedBuild("rutis").projectDir) }
}
