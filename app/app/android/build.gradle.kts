allprojects {
    repositories {
        // The engine (group io.flutter) lives only in the repository the
        // Flutter Gradle plugin adds after these, and Gradle ends a lookup at
        // a repository that errors: asked first, a Maven Central rate-limiting
        // a CI runner (429) fails every engine lookup the cache cannot answer.
        google { content { excludeGroup("io.flutter") } }
        mavenCentral { content { excludeGroup("io.flutter") } }
    }
}

val newBuildDir: Directory =
    rootProject.layout.buildDirectory
        .dir("../../build")
        .get()
rootProject.layout.buildDirectory.value(newBuildDir)

subprojects {
    val newSubprojectBuildDir: Directory = newBuildDir.dir(project.name)
    project.layout.buildDirectory.value(newSubprojectBuildDir)
}
subprojects {
    project.evaluationDependsOn(":app")
}

tasks.register<Delete>("clean") {
    delete(rootProject.layout.buildDirectory)
}
